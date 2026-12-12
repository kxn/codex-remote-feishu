package wrapper

import (
	"context"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/appserverargs"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/debuglog"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type childSession struct {
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	stdout      io.Reader
	stderr      io.Reader
	stdoutClose io.Closer
	stderrClose io.Closer
	generation  int64
	waitErr     chan error
	exited      chan struct{}
	cancel      context.CancelFunc
	ioCancel    context.CancelFunc
	writeCancel context.CancelFunc
	stdoutDone  chan struct{}
	stderrDone  chan struct{}
	writeDone   chan struct{}
	cleanupTree func()
}

func (a *App) resolveCodexBinary(childEnv []string) (config.ResolvedBackendBinary, error) {
	configured := strings.TrimSpace(a.config.CodexRealBinary)
	if a.childEnvValue(config.CodexRealBinaryEnv) == "" && strings.TrimSpace(a.config.ConfigPath) != "" {
		if loaded, err := config.LoadAppConfigAtPath(a.config.ConfigPath); err == nil {
			if fromCfg := strings.TrimSpace(loaded.Config.Wrapper.CodexRealBinary); fromCfg != "" {
				configured = fromCfg
			}
		}
	}
	if configured == "" {
		configured = "codex"
	}
	return ResolveNormalCodexBinaryDetailedWithEnv(a.config.ConfigPath, configured, childEnv, true)
}

func (a *App) launchCodexChildSession(ctx context.Context, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (*childSession, error) {
	privateArgs, err := appserverargs.PrivateStdioArgs(a.config.Args)
	if err != nil {
		return nil, err
	}
	childArgs, childEnv := a.buildCodexChildLaunch(privateArgs)
	childEnv = appserverargs.PrivateStdioEnv(childEnv)
	resolved, err := a.resolveCodexBinary(childEnv)
	if err != nil {
		return nil, err
	}
	a.recordResolvedBackendBinary(resolved)
	log.Printf("wrapper: launching backend=codex binary=%s realpath=%s source=%s", resolved.Path, resolved.RealPath, resolved.Source)
	return a.spawnBootstrappedChildSession(ctx, "child", resolved.Path, childArgs, childEnv, func(childStdin io.WriteCloser, childStdout io.Reader) (io.Reader, error) {
		return a.bootstrapHeadlessCodex(childStdin, childStdout, rawLogger, reportProblem)
	})
}

func (a *App) spawnBootstrappedChildSession(
	ctx context.Context,
	startLabel string,
	binaryPath string,
	childArgs []string,
	childEnv []string,
	bootstrap func(childStdin io.WriteCloser, childStdout io.Reader) (io.Reader, error),
) (*childSession, error) {
	childCtx, childCancel := context.WithCancel(ctx)
	cmd := execlaunch.CommandContextWithEnv(childCtx, binaryPath, childEnv, childArgs...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Dir = pathcanon.Native(a.config.WorkspaceRoot)

	cleanupTree := execlaunch.PrepareHeadlessProcessTree(cmd)
	childStdin, childStdout, childStderr, err := startChild(cmd)
	if err != nil {
		childCancel()
		return nil, err
	}
	a.debugf("%s started: binary=%s pid=%d cwd=%s", startLabel, binaryPath, cmd.Process.Pid, a.config.WorkspaceRoot)

	bootstrappedStdout, err := a.runChildBootstrap(ctx, wrapperBootstrapTimeout, childCancel, func() (io.Reader, error) {
		return bootstrap(childStdin, childStdout)
	})
	if err != nil {
		childCancel()
		cleanupTree()
		_ = cmd.Wait()
		closeChildSessionPipes(&childSession{stdin: childStdin, stdoutClose: childStdout, stderrClose: childStderr})
		return nil, err
	}

	waitErr := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		cleanupTree()
		waitErr <- err
		close(exited)
	}()

	return &childSession{
		cmd:         cmd,
		stdin:       childStdin,
		stdout:      bootstrappedStdout,
		stderr:      childStderr,
		stdoutClose: childStdout,
		stderrClose: childStderr,
		waitErr:     waitErr,
		exited:      exited,
		cancel:      childCancel,
		cleanupTree: cleanupTree,
	}, nil
}

// runChildBootstrap bounds the synthetic initialize handshake. A child that
// never answers initialize would otherwise block the launch forever, keeping
// the session process and its whole child tree resident and accumulating under
// repeated launches (issue #910). On timeout or parent cancellation the child
// context is cancelled so the process is killed and its stdout pipe closes,
// which unblocks the bootstrap goroutine and lets it drain into the buffered
// channel instead of leaking. The caller still owns reaping via cmd.Wait().
func (a *App) runChildBootstrap(ctx context.Context, timeout time.Duration, childCancel context.CancelFunc, boot func() (io.Reader, error)) (io.Reader, error) {
	type bootstrapResult struct {
		stdout io.Reader
		err    error
	}
	done := make(chan bootstrapResult, 1)
	go func() {
		stdout, err := boot()
		done <- bootstrapResult{stdout, err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-done:
		return res.stdout, res.err
	case <-ctx.Done():
		childCancel()
		return nil, ctx.Err()
	case <-timer.C:
		childCancel()
		return nil, fmt.Errorf("child bootstrap: initialize response not received within %s", timeout)
	}
}

func startChildSessionIO(ctx context.Context, session *childSession, parentStdout, parentStderr io.Writer, writeCh chan []byte, runtime backendRuntime, client relayEventSender, commandResponses *commandResponseTracker, turnTracker *runtimeTurnTracker, activeGeneration *childGeneration, generation int64, errCh chan<- error, debugf func(string, ...any), rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) {
	if session == nil {
		return
	}
	session.generation = generation
	ioCtx, ioCancel := context.WithCancel(ctx)
	session.ioCancel = ioCancel
	writeCtx, writeCancel := context.WithCancel(ioCtx)
	session.writeCancel = writeCancel
	session.writeDone = make(chan struct{})
	session.stdoutDone = make(chan struct{})
	session.stderrDone = make(chan struct{})
	go writeLoop(writeCtx, session.stdin, writeCh, runtime, errCh, debugf, rawLogger, reportProblem, session.writeDone)
	go stdoutLoop(ioCtx, session.stdout, parentStdout, writeCh, runtime, client, commandResponses, turnTracker, activeGeneration, generation, errCh, debugf, rawLogger, reportProblem, session.stdoutDone)
	go streamCopy(ioCtx, session.stderr, parentStderr, errCh, session.stderrDone)
}

func signalStopChildSession(session *childSession, debugf func(string, ...any)) {
	if session == nil {
		return
	}
	if session.writeCancel != nil {
		session.writeCancel()
	}
	if session.ioCancel != nil {
		session.ioCancel()
	}
	if session.cleanupTree != nil {
		session.cleanupTree()
	} else if session.cmd != nil && session.cmd.Process != nil && session.cmd.Process.Pid > 0 {
		if err := relayruntime.TerminateProcess(session.cmd.Process.Pid, wrapperChildStopGrace); err != nil && debugf != nil {
			debugf("child stop failed: pid=%d err=%v", session.cmd.Process.Pid, err)
		}
	}
	if session.cancel != nil {
		session.cancel()
	}
}

func stopChildSession(session *childSession, debugf func(string, ...any)) {
	if session == nil {
		return
	}
	signalStopChildSession(session, debugf)
	waitForChildSessionExit(session, wrapperChildWaitTimeout)
	closeChildSessionPipes(session)
}

func waitForChildSessionExit(session *childSession, timeout time.Duration) {
	if session == nil || timeout <= 0 {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	if session.exited != nil {
		select {
		case <-session.exited:
		case <-timer.C:
		}
		return
	}
	if session.waitErr != nil {
		select {
		case <-session.waitErr:
		case <-timer.C:
		}
	}
}

func closeChildSessionPipes(session *childSession) {
	if session == nil {
		return
	}
	if session.stdin != nil {
		_ = session.stdin.Close()
	}
	if session.stdoutClose != nil {
		_ = session.stdoutClose.Close()
	}
	if session.stderrClose != nil {
		_ = session.stderrClose.Close()
	}
}

func waitForSessionIOStopped(session *childSession, timeout time.Duration) {
	if session == nil || timeout <= 0 {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	wait := func(done <-chan struct{}) bool {
		if done == nil {
			return true
		}
		select {
		case <-done:
			return true
		case <-deadline.C:
			return false
		}
	}
	if !wait(session.writeDone) {
		return
	}
	if !wait(session.stdoutDone) {
		return
	}
	_ = wait(session.stderrDone)
}

func waitForSessionStdoutStopped(session *childSession, timeout time.Duration) bool {
	if session == nil || session.stdoutDone == nil || timeout <= 0 {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-session.stdoutDone:
		return true
	case <-timer.C:
		return false
	}
}

func (a *App) restartChildSession(ctx context.Context, request restartRequest, current *childSession, parentStdout, parentStderr io.Writer, writeCh chan []byte, client relayEventSender, commandResponses *commandResponseTracker, turnTracker *runtimeTurnTracker, activeGeneration *childGeneration, generation int64, errCh chan<- error, rawLogger *debuglog.RawLogger, reportProblem func(agentproto.ErrorInfo)) (*childSession, error) {
	if err := activeGeneration.prepare(generation, func() error {
		return a.runtime.PrepareChildRestart(request.CommandID, derefRestartDispatchPlan(request.DispatchPlan), request.CodexResume)
	}); err != nil {
		return nil, err
	}
	// Prepare and generation advancement are atomic with stdout observation.
	// Stop/wait and launch stay outside that gate: a blocked pipe must not stop
	// restart from canceling old IO. NativeSession supplies a fresh write queue
	// so any old followups remain owned by the stopped child.
	signalStopChildSession(current, a.debugf)
	waitForSessionIOStopped(current, wrapperChildWaitTimeout)
	waitForChildSessionExit(current, wrapperChildStopGrace)
	closeChildSessionPipes(current)
	next, err := a.runtime.Launch(ctx, a, rawLogger, reportProblem)
	if err != nil {
		return nil, agentproto.ErrorInfo{
			Code:      "child_restart_launch_failed",
			Layer:     "wrapper",
			Stage:     "restart_child_launch",
			Operation: string(agentproto.CommandProcessChildRestart),
			Message:   "wrapper 无法拉起新的 provider 子进程。",
			CommandID: request.CommandID,
			Retryable: true,
			Details:   err.Error(),
		}
	}
	if next == nil {
		return nil, agentproto.ErrorInfo{
			Code:      "child_restart_launch_failed",
			Layer:     "wrapper",
			Stage:     "restart_child_launch",
			Operation: string(agentproto.CommandProcessChildRestart),
			Message:   "wrapper 无法为当前 backend 启动新的 provider child。",
			Retryable: true,
			CommandID: request.CommandID,
		}
	}
	startChildSessionIO(ctx, next, parentStdout, parentStderr, writeCh, a.runtime, client, commandResponses, turnTracker, activeGeneration, generation, errCh, a.debugf, rawLogger, reportProblem)
	restoreClient := client
	if !request.EmitEvent {
		restoreClient = nil
	}
	if err := a.restoreChildSessionContext(ctx, request.CommandID, writeCh, restoreClient, reportProblem); err != nil {
		return next, err
	}
	return next, nil
}

func derefRestartDispatchPlan(dispatchPlan *agentproto.PromptDispatchPlan) agentproto.PromptDispatchPlan {
	if dispatchPlan == nil {
		return agentproto.PromptDispatchPlan{}
	}
	return *dispatchPlan
}

func (a *App) restoreChildSessionContext(ctx context.Context, commandID string, writeCh chan []byte, client relayEventSender, reportProblem func(agentproto.ErrorInfo)) error {
	frame, requestID, ok, err := a.runtime.BuildChildRestartRestoreFrame(commandID)
	if err != nil {
		problem := agentproto.ErrorInfo{Code: "child_restart_restore_build_failed", Layer: "wrapper", Stage: "restart_child_restore_build", Operation: string(agentproto.CommandProcessChildRestart), Message: "wrapper 无法构造重启后的 thread 恢复请求。", Details: err.Error(), CommandID: commandID, Retryable: true}.Normalize()
		emitChildRestartOutcome(client, commandID, "", agentproto.ChildRestartStatusFailed, &problem, reportProblem)
		return problem
	}

	if !ok {
		emitChildRestartOutcome(client, commandID, "", agentproto.ChildRestartStatusSucceeded, nil, reportProblem)
		return nil
	}
	select {
	case writeCh <- frame:
		return nil
	case <-ctx.Done():
		a.runtime.CancelChildRestartRestore(requestID)
		return ctx.Err()
	}
}

func emitChildRestartOutcome(client relayEventSender, commandID, threadID string, status agentproto.ChildRestartStatus, problem *agentproto.ErrorInfo, reportProblem func(agentproto.ErrorInfo)) {
	if client == nil {
		return
	}
	event := agentproto.NewChildRestartUpdatedEvent(commandID, threadID, status, problem)
	if err := client.SendEvents([]agentproto.Event{event}); err != nil && reportProblem != nil {
		reportProblem(agentproto.ErrorInfoFromError(err, agentproto.ErrorInfo{
			Code:      "relay_send_restart_outcome_failed",
			Layer:     "wrapper",
			Stage:     "forward_server_events",
			Operation: string(agentproto.CommandProcessChildRestart),
			Message:   "wrapper 无法把 child restart outcome 发送到 relay。",
			CommandID: commandID,
			ThreadID:  threadID,
			Retryable: true,
		}))
	}
}
