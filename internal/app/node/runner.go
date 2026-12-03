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

	mu   sync.Mutex
	runs map[string]*managedRunEntry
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

	m.mu.Lock()
	if existing, ok := m.runs[runID]; ok {
		m.mu.Unlock()
		return existing, true, nil
	}
	if m.cfg.MaxConcurrentRuns > 0 && len(m.runs) >= m.cfg.MaxConcurrentRuns {
		m.mu.Unlock()
		return nil, false, fmt.Errorf("node maxConcurrentRuns (%d) reached", m.cfg.MaxConcurrentRuns)
	}
	mat, err := MaterializeBackendConfig(req.RoleHome, req.WorkDir, "", req)
	if err != nil {
		m.mu.Unlock()
		return nil, false, err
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
	execFn := m.executor
	m.runs[runID] = entry
	m.mu.Unlock()

	go func() {
		defer close(entry.done)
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

func defaultCLIRunExecutor(ctx context.Context, _ NodeConfig, req team.RunDispatchRequest, mat *MaterializedBackendEnv, emit func(team.RunStreamEvent)) (*team.RunDispatchResult, error) {
	args := append([]string(nil), mat.Args...)
	args = append(args, req.Prompt)
	mergedEnv := append(os.Environ(), mat.Env...)
	cmd := execlaunch.CommandContextWithEnv(ctx, mat.Binary, mergedEnv, args...)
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

	var outBuf strings.Builder
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		outBuf.WriteString(line)
		outBuf.WriteByte('\n')
		if emit != nil {
			emit(team.RunStreamEvent{
				RunID:  req.RunID,
				Kind:   "delta",
				ItemID: "stdout",
				Text:   line + "\n",
			})
		}
	}
	waitErr := cmd.Wait()
	text := strings.TrimSpace(outBuf.String())
	if waitErr != nil {
		status := string(team.RunFailed)
		if ctx.Err() == context.Canceled {
			status = string(team.RunCanceled)
		}
		return &team.RunDispatchResult{
			RunID:     req.RunID,
			SessionID: req.SessionID,
			FinalText: text,
			Status:    status,
			Reason:    waitErr.Error(),
		}, waitErr
	}
	return &team.RunDispatchResult{
		RunID:     req.RunID,
		SessionID: req.SessionID,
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
