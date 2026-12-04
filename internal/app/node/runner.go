package node

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

type RunExecutor func(ctx context.Context, cfg NodeConfig, req team.RunDispatchRequest, mat *MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error)

type managedRunEntry struct {
	info   team.ManagedProcInfo
	cancel context.CancelFunc
	done   chan struct{}
	result *team.RunDispatchResult
	err    error
}

type RunManager struct {
	cfg      NodeConfig
	executor RunExecutor

	mu        sync.Mutex
	runs      map[string]*managedRunEntry
	upgrading map[string]bool
	wg        sync.WaitGroup
}

func (m *RunManager) WaitAll() {
	if m == nil {
		return
	}
	m.wg.Wait()
}

func NewRunManager(cfg NodeConfig, executor RunExecutor) *RunManager {
	if executor == nil {
		executor = defaultCLIRunExecutor
	}
	return &RunManager{
		cfg:      cfg.Normalized(""),
		executor: executor,
		runs:     map[string]*managedRunEntry{},
	}
}

func (m *RunManager) SetExecutor(exec RunExecutor) {
	if m == nil {
		return
	}
	if exec == nil {
		exec = defaultCLIRunExecutor
	}
	m.mu.Lock()
	m.executor = exec
	m.mu.Unlock()
}

func (m *RunManager) ActiveCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.runs)
}

func (m *RunManager) ListProcs() []team.ManagedProcInfo {
	if m == nil {
		return []team.ManagedProcInfo{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]team.ManagedProcInfo, 0, len(m.runs))
	for _, entry := range m.runs {
		out = append(out, entry.info)
	}
	return out
}

func (m *RunManager) HasActiveBackendRuns(backend string) bool {
	if m == nil {
		return false
	}
	target := strings.ToLower(strings.TrimSpace(backend))
	if target == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, entry := range m.runs {
		if entry != nil && strings.ToLower(strings.TrimSpace(entry.info.Backend)) == target {
			return true
		}
	}
	return false
}

// StartRun starts execution idempotently by req.RunID and streams events asynchronously via emit.
func (m *RunManager) StartRun(parentCtx context.Context, req team.RunDispatchRequest, emit func(team.RunStreamEvent)) (*managedRunEntry, bool, error) {
	runID := strings.TrimSpace(req.RunID)
	if runID == "" {
		return nil, false, fmt.Errorf("run_id is required")
	}

	req.RunID = runID
	m.mu.Lock()
	if existing, ok := m.runs[runID]; ok {
		m.mu.Unlock()
		return existing, true, nil
	}
	restored, restoreErr := claimPreparedRunContext(m.cfg, req)
	if restoreErr != nil {
		m.mu.Unlock()
		return nil, false, restoreErr
	}
	req = restored
	retained := false
	defer func() {
		if !retained {
			cleanupNodeRunContext(m.cfg, req.RunID, req.RuntimeDir)
		}
	}()
	backend := strings.ToLower(strings.TrimSpace(req.Backend))
	if backend == "" {
		backend = "codex"
	}
	if m.upgrading[backend] {
		m.mu.Unlock()
		return nil, false, fmt.Errorf("%w: backend %s upgrade in progress", ErrBackendBusy, backend)
	}
	if m.cfg.MaxConcurrentRuns > 0 && len(m.runs) >= m.cfg.MaxConcurrentRuns {
		m.mu.Unlock()
		return nil, false, fmt.Errorf("node maxConcurrentRuns (%d) reached", m.cfg.MaxConcurrentRuns)
	}
	mat, err := MaterializeRunBackendConfig(req)
	if err != nil {
		m.mu.Unlock()
		return nil, false, err
	}
	if tokFile := strings.TrimSpace(req.TokenFilePath); tokFile != "" {
		mat.Env = append(mat.Env, "TEAMCTL_TOKEN_FILE="+tokFile, "TEAMCTL_AUTH_FILE="+tokFile)
	}
	if hubURL := strings.TrimSpace(m.cfg.HubBaseURL); hubURL != "" {
		mat.Env = append(mat.Env, "TEAMCTL_URL="+hubURL)
	}
	if nodeID := strings.TrimSpace(m.cfg.NodeID); nodeID != "" {
		mat.Env = append(mat.Env, "TEAMCTL_NODE_ID="+nodeID)
	}
	if secret := strings.TrimSpace(m.cfg.NodeSecret); secret != "" {
		mat.Env = append(mat.Env, "TEAMCTL_NODE_SECRET="+secret)
	}
	if projID := strings.TrimSpace(req.ProjectID); projID != "" {
		mat.Env = append(mat.Env, "TEAMCTL_PROJECT_ID="+projID)
	}
	runCtx, cancel := context.WithCancel(parentCtx)
	entry := &managedRunEntry{
		info: team.ManagedProcInfo{
			RunID:     runID,
			RoleID:    req.RoleID,
			Backend:   mat.Backend,
			WorkDir:   req.WorkDir,
			StartedAt: time.Now().UTC(),
		},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	runCtx = context.WithValue(runCtx, nodeProcessObserverKey{}, func(pid int) { m.mu.Lock(); entry.info.PID = pid; m.mu.Unlock() })
	execFn := m.executor
	m.runs[runID] = entry
	m.wg.Add(1)
	retained = true
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		defer close(entry.done)
		defer cleanupNodeRunContext(m.cfg, req.RunID, req.RuntimeDir)
		defer func() {
			cancel()
			m.mu.Lock()
			delete(m.runs, runID)
			m.mu.Unlock()
		}()
		wrappedEmit := func(ev team.RunStreamEvent) {
			if strings.TrimSpace(ev.Text) != "" || ev.Kind == "exit" {
				appendNodeRunLog(m.cfg.StateDir, runID, fmt.Sprintf("[%s] %s %s", ev.Kind, ev.Status, ev.Text))
			}
			if emit != nil {
				emit(ev)
			}
		}
		res, execErr := execFn(runCtx, m.cfg, req, mat, wrappedEmit)
		entry.result = res
		entry.err = execErr
		status := string(team.RunDone)
		var sessionID, turnID, reason, finalText string
		if res != nil {
			if strings.TrimSpace(res.Status) != "" {
				status = res.Status
			}
			sessionID = res.SessionID
			turnID = res.TurnID
			reason = res.Reason
			finalText = res.FinalText
		} else if execErr != nil {
			if runCtx.Err() == context.Canceled {
				status = string(team.RunCanceled)
			} else {
				status = string(team.RunFailed)
			}
			reason = execErr.Error()
		}
		if execErr != nil {
			if status == string(team.RunDone) {
				status = string(team.RunFailed)
				if runCtx.Err() == context.Canceled {
					status = string(team.RunCanceled)
				}
			}
			if reason == "" {
				reason = execErr.Error()
			}
		}
		if runCtx.Err() == context.Canceled && status == string(team.RunDone) {
			status = string(team.RunCanceled)
			reason = runCtx.Err().Error()
		}

		if status == string(team.RunDone) &&
			strings.TrimSpace(req.ProjectID) != "" &&
			strings.TrimSpace(req.WorkDir) != "" &&
			strings.TrimSpace(req.WorktreeBranch) != "" &&
			strings.TrimSpace(m.cfg.HubBaseURL) != "" {
			pushCtx, pushCancel := context.WithTimeout(runCtx, 20*time.Second)
			if pErr := pushCompletedRunBranch(pushCtx, m.cfg, req); pErr != nil {
				status = string(team.RunFailed)
				reason = "git_relay_push_failed: " + RedactSecrets(pErr.Error())
				appendNodeRunLog(m.cfg.StateDir, runID, "[git] "+reason)
			}
			pushCancel()
		}
		if res != nil {
			res.Status = status
			res.Reason = reason
		}
		appendNodeRunLog(m.cfg.StateDir, runID, fmt.Sprintf("[exit] status=%s reason=%s", status, reason))
		if emit != nil {
			if finalText != "" {
				emit(team.RunStreamEvent{
					RunID:  runID,
					Kind:   "final",
					ItemID: "final",
					Text:   finalText,
				})
			}
			emit(team.RunStreamEvent{
				RunID:     runID,
				Kind:      "exit",
				SessionID: sessionID,
				TurnID:    turnID,
				Status:    status,
				Reason:    reason,
			})
		}
	}()

	return entry, false, nil
}

func (m *RunManager) CancelRun(runID, _ string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	entry := m.runs[strings.TrimSpace(runID)]
	m.mu.Unlock()
	if entry == nil {
		return false
	}
	if entry.cancel != nil {
		entry.cancel()
	}
	return true
}

func (m *RunManager) CancelAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	entries := make([]*managedRunEntry, 0, len(m.runs))
	for _, entry := range m.runs {
		entries = append(entries, entry)
	}
	m.mu.Unlock()
	for _, entry := range entries {
		if entry.cancel != nil {
			entry.cancel()
		}
	}
}

var turnFinishWaitGrace = 2 * time.Second

func defaultCLIRunExecutor(ctx context.Context, cfg NodeConfig, req team.RunDispatchRequest, mat *MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
	if mat.ACPOptions != nil {
		return executeACPRun(ctx, cfg, req, mat, emit)
	}
	prompt, standingDispatch, err := prepareNodeRunPrompt(cfg, req, mat)
	if err != nil {
		return nil, err
	}

	args := append([]string(nil), mat.Args...)
	args = append(args, prompt)
	mergedEnv := config.SupplementDetachedPATH(append(os.Environ(), mat.Env...))
	binary, err := resolveNodeCLIBinary(mat.Backend, mat.Binary, mergedEnv)
	if err != nil {
		return nil, err
	}
	cmd := execlaunch.CommandContextWithEnv(ctx, binary, mergedEnv, args...)
	cmd.Stdin = nil
	cleanupTree := execlaunch.PrepareHeadlessProcessTree(cmd)
	stderrBuf := newCappedBuffer(64 * 1024)
	cmd.Stderr = stderrBuf
	if strings.TrimSpace(req.WorkDir) != "" {
		cmd.Dir = req.WorkDir
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	observeNodeProcess(ctx, cmd.Process.Pid)
	defer cleanupTree()

	acc := newCLIStreamAccumulator(mat.Backend)
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		acc.ConsumeLine(sc.Text(), req.RunID, emit)
		if acc.TurnFinished() {
			break
		}
	}
	if sc.Err() != nil {
		cleanupTree()
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	var (
		waitErr           error
		reapedAfterResult bool
	)
	if acc.TurnFinished() {
		timer := time.NewTimer(turnFinishWaitGrace)
		select {
		case waitErr = <-waitCh:
			timer.Stop()
		case <-timer.C:
			reapedAfterResult = true
			appendNodeRunLog(cfg.StateDir, req.RunID, "[runner] process held open after terminal result; cleaned up process group")
			cleanupTree()
			select {
			case waitErr = <-waitCh:
			case <-time.After(2 * time.Second):
			}
		}
	} else {
		waitErr = <-waitCh
	}
	stderrText := strings.TrimSpace(execlaunch.DecodeConsoleOutput(stderrBuf.Bytes()))
	if stderrText != "" {
		appendNodeRunLog(cfg.StateDir, req.RunID, "[stderr] "+stderrText)
	}
	text := acc.FinalText()
	sessionID := acc.SessionID(req.SessionID)
	if detail := strings.TrimSpace(acc.ErrorSummary()); detail != "" && ctx.Err() == nil {
		return &team.RunDispatchResult{
			RunID:     req.RunID,
			SessionID: sessionID,
			FinalText: text,
			Status:    string(team.RunFailed),
			Reason:    detail,
		}, fmt.Errorf("%s", detail)
	}
	if reapedAfterResult && ctx.Err() == nil {
		waitErr = nil
	}
	if acc.isStructured() && !acc.TurnFinished() && waitErr == nil {
		waitErr = fmt.Errorf("%s exited without terminal protocol result", mat.Backend)
	}
	if sc.Err() != nil && waitErr == nil {
		waitErr = fmt.Errorf("read backend stream: %w", sc.Err())
	}
	if ctx.Err() != nil && waitErr == nil {
		waitErr = ctx.Err()
	}
	if waitErr != nil {
		status := string(team.RunFailed)
		if ctx.Err() == context.Canceled {
			status = string(team.RunCanceled)
		}
		reason := waitErr.Error()
		detail := strings.TrimSpace(acc.ErrorSummary())
		if detail == "" && stderrText != "" {
			detail = strings.TrimSpace(RedactSecrets(stderrText))
			if len(detail) > 400 {
				detail = detail[len(detail)-400:]
			}
		}
		if detail != "" {
			reason = fmt.Sprintf("%s: %s", reason, detail)
		}
		return &team.RunDispatchResult{
			RunID:     req.RunID,
			SessionID: sessionID,
			FinalText: text,
			Status:    status,
			Reason:    reason,
		}, waitErr
	}
	standingDispatch.commit(sessionID)
	return &team.RunDispatchResult{
		RunID:     req.RunID,
		SessionID: sessionID,
		FinalText: text,
		Status:    string(team.RunDone),
	}, nil
}

func appendNodeRunLog(stateDir, runID, text string) {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		return
	}
	logsDir := filepath.Join(stateDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		return
	}
	redacted := strings.TrimSpace(RedactSecrets(text))
	if redacted == "" {
		return
	}
	if len(redacted) > 4096 {
		redacted = redacted[:4096] + "..."
	}
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().UTC().Format(time.RFC3339), sanitizeNodeToken(runID, "node"), redacted)
	for _, path := range []string{
		filepath.Join(logsDir, "node.log"),
		filepath.Join(logsDir, "run-"+sanitizeNodeToken(runID, "run")+".log"),
	} {
		if strings.TrimSpace(runID) == "" && strings.Contains(path, "run-") {
			continue
		}
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
		}
	}
}
