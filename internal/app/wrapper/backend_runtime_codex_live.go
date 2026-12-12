package wrapper

import (
	"context"
	"io"
	"log"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/adapter/codex"
	"github.com/kxn/codex-remote-feishu/internal/codexdaemon"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
)

type codexLiveBackendRuntime struct {
	mu           sync.Mutex
	translator   *codex.Translator
	shellCommand *shellCommandRuntime
	conn         *codexdaemon.Conn
	activeThread string
}

func newCodexLiveBackendRuntime(cfg Config) *codexLiveBackendRuntime {
	return &codexLiveBackendRuntime{
		translator:   codex.NewSharedDaemonTranslator(cfg.InstanceID),
		shellCommand: newShellCommandRuntime(cfg.RuntimePaths.StateDir, cfg.InstanceID),
	}
}

func (r *codexLiveBackendRuntime) Backend() agentproto.Backend {
	return agentproto.BackendCodexLive
}

func (r *codexLiveBackendRuntime) Capabilities() agentproto.Capabilities {
	return agentproto.DefaultCapabilitiesForBackend(agentproto.BackendCodexLive)
}

func (r *codexLiveBackendRuntime) Launch(ctx context.Context, app *App, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (*childSession, error) {
	if app == nil {
		return nil, nil
	}
	return app.launchCodexLiveSession(ctx, rawLogger, reportProblem, r)
}

func (a *App) launchCodexLiveSession(
	ctx context.Context,
	rawLogger *debuglog.RawLogger,
	reportProblem func(agentproto.ErrorInfo),
	rt *codexLiveBackendRuntime,
) (*childSession, error) {
	childEnv := a.buildCodexLiveEnv()
	codexBin := "codex"
	if resolved, err := a.resolveCodexBinary(childEnv); err == nil {
		a.recordResolvedBackendBinary(resolved)
		codexBin = resolved.Path
	}
	info, err := codexdaemon.Probe(ctx, codexBin, childEnv)
	if err != nil {
		return nil, agentproto.ErrorInfo{
			Code:      "codex_live_daemon_unavailable",
			Layer:     "wrapper",
			Stage:     "launch",
			Operation: "codex_live.probe",
			Message:   err.Error(),
			Details:   info.Reason,
			Retryable: true,
		}
	}
	conn, err := codexdaemon.Dial(ctx, info, childEnv)
	if err != nil {
		return nil, agentproto.ErrorInfo{
			Code:      "codex_live_dial_failed",
			Layer:     "wrapper",
			Stage:     "launch",
			Operation: "codex_live.dial",
			Message:   "连接 Codex 共享 daemon 失败。",
			Details:   err.Error(),
			Retryable: true,
		}
	}
	rt.mu.Lock()
	rt.conn = conn
	rt.mu.Unlock()

	log.Printf("wrapper: connected codex-live binary=%s socket=%s version=%s", codexBin, info.SocketPath, info.AppServerVersion)
	bridge := conn.NewLineBridge()
	bootCtx, bootCancel := context.WithTimeout(ctx, wrapperBootstrapTimeout)
	defer bootCancel()

	type bootResult struct {
		stdout io.Reader
		err    error
	}
	bootCh := make(chan bootResult, 1)
	go func() {
		out, bErr := a.bootstrapHeadlessCodex(bridge.Stdin, bridge.Stdout, rawLogger, reportProblem)
		bootCh <- bootResult{stdout: out, err: bErr}
	}()
	var bootstrappedStdout io.Reader
	select {
	case res := <-bootCh:
		if res.err != nil {
			_ = conn.Close()
			return nil, res.err
		}
		bootstrappedStdout = res.stdout
	case <-bootCtx.Done():
		_ = conn.Close()
		return nil, bootCtx.Err()
	}

	emptyStderr := io.NopCloser(strings.NewReader(""))
	return &childSession{
		stdin:       bridge.Stdin,
		stdout:      bootstrappedStdout,
		stderr:      emptyStderr,
		stdoutClose: bridge.Stdout,
		stderrClose: emptyStderr,
		waitErr:     bridge.WaitCh,
		exited:      bridge.Exited,
		cleanupTree: func() {
			rt.unsubscribeActiveOnClose()
			_ = conn.Close()
		},
	}, nil
}

func (a *App) buildCodexLiveEnv() []string {
	return a.childBaseEnv()
}

func (r *codexLiveBackendRuntime) ObserveClient(line []byte) (runtimeObserveResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.translator.ObserveClient(line)
	if err != nil {
		return runtimeObserveResult{}, err
	}
	return runtimeObserveResult{
		Events:          result.Events,
		OutboundToChild: result.OutboundToCodex,
		Suppress:        result.Suppress,
	}, nil
}

func (r *codexLiveBackendRuntime) ObserveServer(line []byte) (runtimeObserveResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result, err := r.translator.ObserveServer(line)
	if err != nil {
		return runtimeObserveResult{}, err
	}
	r.shellCommand.observeEvents(result.Events)
	return runtimeObserveResult{
		Events:           result.Events,
		OutboundToChild:  result.OutboundToCodex,
		OutboundToParent: result.OutboundToParent,
		Suppress:         result.Suppress,
	}, nil
}

func (r *codexLiveBackendRuntime) TranslateCommand(command agentproto.Command) (runtimeCommandResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if command.Kind == agentproto.CommandThreadSubscribe && strings.TrimSpace(command.Target.ThreadID) != "" {
		r.activeThread = strings.TrimSpace(command.Target.ThreadID)
	} else if command.Kind == agentproto.CommandThreadUnsubscribe && strings.TrimSpace(command.Target.ThreadID) == r.activeThread {
		r.activeThread = ""
	}
	translatedCommand := command
	cleanup := func(bool) {}
	if command.Kind == agentproto.CommandThreadShellCommand {
		var err error
		translatedCommand, cleanup, err = r.shellCommand.prepare(command)
		if err != nil {
			return runtimeCommandResult{}, err
		}
	}
	outbound, err := r.translator.TranslateCommand(translatedCommand)
	if err != nil {
		cleanup(false)
		return runtimeCommandResult{}, err
	}
	result := runtimeCommandResult{Phases: singleRuntimeCommandPhases(outbound)}
	if command.Kind == agentproto.CommandTurnSteer && len(result.Phases) > 0 {
		gate, err := newTurnSteerResponseGate(command, outbound[0])
		if err != nil {
			return runtimeCommandResult{}, err
		}
		result.Phases[0].ResponseGate = gate
	}
	if command.Kind == agentproto.CommandThreadShellCommand && len(result.Phases) > 0 {
		gate, err := newShellCommandResponseGate(command, outbound[0])
		if err != nil {
			cleanup(false)
			return runtimeCommandResult{}, err
		}
		result.Phases[0].ResponseGate = gate
		result.Phases[0].Cleanup = cleanup
		result.Phases[0].PreserveOnTimeout = true
	}
	return result, nil
}

func (r *codexLiveBackendRuntime) unsubscribeActiveOnClose() {
	r.mu.Lock()
	conn := r.conn
	seen := make(map[string]struct{}, 4)
	var threadIDs []string
	for _, tid := range r.translator.SubscribedThreadIDs() {
		tid = strings.TrimSpace(tid)
		if tid == "" {
			continue
		}
		if _, dup := seen[tid]; dup {
			continue
		}
		seen[tid] = struct{}{}
		threadIDs = append(threadIDs, tid)
	}
	if active := strings.TrimSpace(r.activeThread); active != "" {
		if _, dup := seen[active]; !dup {
			threadIDs = append(threadIDs, active)
		}
	}
	r.activeThread = ""
	if conn != nil {
		for _, threadID := range threadIDs {
			if frames, err := r.translator.TranslateCommand(agentproto.Command{
				Kind:   agentproto.CommandThreadUnsubscribe,
				Target: agentproto.Target{ThreadID: threadID},
			}); err == nil && len(frames) > 0 {
				for _, frame := range frames {
					_ = conn.WriteMessage(frame)
				}
			}
		}
	}
	r.mu.Unlock()
}

func (r *codexLiveBackendRuntime) Cleanup() {
	if r == nil {
		return
	}
	r.unsubscribeActiveOnClose()
	r.mu.Lock()
	conn := r.conn
	r.conn = nil
	r.shellCommand.cleanupCurrentRuntime()
	r.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (r *codexLiveBackendRuntime) SetDebugLogger(debugLog func(string, ...any)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.translator != nil {
		r.translator.SetDebugLogger(debugLog)
	}
}

func (r *codexLiveBackendRuntime) PrepareChildRestart(string, agentproto.PromptDispatchPlan, *agentproto.CodexResumePolicy) error {
	return nil
}

func (r *codexLiveBackendRuntime) BuildChildRestartRestoreFrame(string) ([]byte, string, bool, error) {
	return nil, "", false, nil
}

func (r *codexLiveBackendRuntime) CancelChildRestartRestore(string) {}
