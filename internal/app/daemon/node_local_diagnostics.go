package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/node"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

// localNodeProcs uses the daemon's registered carriers, including role DMs and
// warm carriers, rather than treating task rows as running OS processes.
func (a *App) localNodeProcs(ctx context.Context) []team.ManagedProcInfo {
	out := []team.ManagedProcInfo{}
	seenPIDs := map[int]bool{}
	add := func(info team.ManagedProcInfo) {
		if info.PID <= 0 || seenPIDs[info.PID] {
			return
		}
		seenPIDs[info.PID] = true
		out = append(out, info)
	}
	tr := a.activeTeamRuntime()
	if tr != nil && tr.Carrier != nil {
		r := tr.Carrier
		r.mu.Lock()
		for _, slots := range []map[string]*teamCarrierSlot{r.slots, r.carrierSlots, r.idleSlots} {
			for _, slot := range slots {
				if slot == nil || slot.remoteBacked || slot.stopping {
					continue
				}
				add(team.ManagedProcInfo{RunID: slot.runID, RoleID: slot.roleID, Backend: string(slot.backend), PID: slot.pid, WorkDir: slot.worktreePath})
			}
		}
		r.mu.Unlock()
		if tr.Store != nil {
			for i := range out {
				if run, err := tr.Store.GetRun(ctx, out[i].RunID); err == nil {
					out[i].StartedAt = run.StartedAt
				}
			}
		}
	}
	a.mu.Lock()
	for instanceID, proc := range a.managedHeadlessRuntime.Processes {
		if proc != nil {
			add(team.ManagedProcInfo{RunID: instanceID, Backend: string(proc.Backend), PID: proc.PID, WorkDir: proc.ThreadCWD, StartedAt: proc.StartedAt})
		}
	}
	a.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

func (a *App) localNodeLogSource(ctx context.Context, runID string) (string, bool) {
	paths := a.snapshotHeadlessRuntime().Paths
	if paths.LogsDir == "" {
		cfg, _ := a.localNodeDebugConfig()
		paths.LogsDir = filepath.Join(cfg.StateDir, "logs")
	}
	if runID = strings.TrimSpace(runID); runID != "" {
		if indexed := lookupRunLogIndex(paths, runID); indexed != "" {
			return indexed, true
		}
		tr := a.activeTeamRuntime()
		if tr != nil && tr.Carrier != nil {
			r := tr.Carrier
			var carrierID string
			r.mu.Lock()
			for _, slots := range []map[string]*teamCarrierSlot{r.slots, r.carrierSlots, r.idleSlots} {
				for _, slot := range slots {
					if slot != nil && !slot.remoteBacked && slot.runID == runID {
						carrierID = slot.carrierInstanceID
					}
				}
			}
			r.mu.Unlock()
			if carrierID != "" {
				if path := relayruntime.HeadlessLogPath(paths, carrierID); diagnosticLogExists(path) {
					return path, true
				}
			}
		}
		if tr != nil && tr.Store != nil {
			if run, err := tr.Store.GetRun(ctx, runID); err == nil && team.NormalizeNodeID(run.NodeID) == team.LocalNodeID && run.CarrierInstanceID != "" {
				if path := relayruntime.HeadlessLogPath(paths, run.CarrierInstanceID); diagnosticLogExists(path) {
					return path, true
				}
			}
		}
	}
	if paths.DaemonLogFile != "" {
		return paths.DaemonLogFile, runID == ""
	}
	return filepath.Join(paths.LogsDir, "codex-remote-relayd.log"), runID == ""
}

func (a *App) localNodeLogs(ctx context.Context, req team.LogTailRequest) ([]string, error) {
	path, exact := a.localNodeLogSource(ctx, req.RunID)
	lines, err := node.TailDiagnosticFile(path, req)
	if err != nil {
		return nil, err
	}
	if !exact {
		notice := fmt.Sprintf("[diagnostic] run_id=%q 日志已不可用或未登记；已回退 daemon 日志。", req.RunID)
		lines = append([]string{notice}, lines...)
	}
	return lines, nil
}

func diagnosticLogExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func (a *App) localNodeBundleSnapshot(ctx context.Context, runID string) (node.DiagnosticBundleSnapshot, error) {
	cfg, version := a.localNodeDebugConfig()
	doctor := node.RunDoctor(ctx, cfg, version)
	lines, err := a.localNodeLogs(ctx, team.LogTailRequest{RunID: runID, MaxLines: 500, MaxBytes: 256 * 1024})
	if err != nil {
		return node.DiagnosticBundleSnapshot{}, err
	}
	return node.DiagnosticBundleSnapshot{
		Doctor: &doctor,
		Procs:  a.localNodeProcs(ctx),
		Config: map[string]any{"node_id": team.LocalNodeID, "state_dir": cfg.StateDir, "logs_dir": a.snapshotHeadlessRuntime().Paths.LogsDir},
		Logs:   lines,
	}, nil
}
