package node

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

const interactiveSessionPIDLedgerName = "interactive-session-pids.json"

var (
	sessionProcessListFn       = relayruntime.ListCurrentUserProcesses
	sessionTerminateVerifiedFn = relayruntime.TerminateVerifiedProcess
)

type persistedSessionPID struct {
	SessionID string    `json:"session_id"`
	Backend   string    `json:"backend"`
	ThreadID  string    `json:"thread_id,omitempty"`
	WorkDir   string    `json:"work_dir,omitempty"`
	PID       int       `json:"pid"`
	StartTime time.Time `json:"start_time,omitempty"`
}

func (m *SessionManager) sessionPIDLedgerPath() string {
	if m == nil || strings.TrimSpace(m.cfg.StateDir) == "" {
		return ""
	}
	return filepath.Join(m.cfg.StateDir, interactiveSessionPIDLedgerName)
}

func (m *SessionManager) recordSessionPID(entry *managedInteractiveSession, pid int) {
	if m == nil || entry == nil || pid <= 0 {
		return
	}
	var startTime time.Time
	if procs, err := sessionProcessListFn(); err == nil {
		for _, p := range procs {
			if p.PID == pid {
				startTime = p.StartTime
				break
			}
		}
	}

	entry.mu.Lock()
	entry.pid = pid
	if !startTime.IsZero() {
		entry.startedAt = startTime
	}
	rec := persistedSessionPID{
		SessionID: entry.id,
		Backend:   entry.backend,
		ThreadID:  entry.threadID,
		WorkDir:   entry.workDir,
		PID:       pid,
		StartTime: startTime,
	}
	entry.mu.Unlock()

	ledgerPath := m.sessionPIDLedgerPath()
	if ledgerPath == "" {
		return
	}
	m.pidLedgerMu.Lock()
	defer m.pidLedgerMu.Unlock()

	records := readPersistedSessionPIDs(ledgerPath)
	records = upsertPersistedSessionPID(records, rec)
	writePersistedSessionPIDs(ledgerPath, records)
}

func (m *SessionManager) removeSessionPID(sessionID string) {
	if m == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	ledgerPath := m.sessionPIDLedgerPath()
	if ledgerPath == "" {
		return
	}
	m.pidLedgerMu.Lock()
	defer m.pidLedgerMu.Unlock()

	records := readPersistedSessionPIDs(ledgerPath)
	if len(records) == 0 {
		return
	}
	filtered := records[:0]
	for _, rec := range records {
		if rec.SessionID != sessionID {
			filtered = append(filtered, rec)
		}
	}
	writePersistedSessionPIDs(ledgerPath, filtered)
}

func readPersistedSessionPIDs(path string) []persistedSessionPID {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil
	}
	var records []persistedSessionPID
	if err := json.Unmarshal(data, &records); err != nil {
		return nil
	}
	return records
}

func upsertPersistedSessionPID(records []persistedSessionPID, rec persistedSessionPID) []persistedSessionPID {
	for i := range records {
		if records[i].SessionID == rec.SessionID {
			records[i] = rec
			return records
		}
	}
	return append(records, rec)
}

func writePersistedSessionPIDs(path string, records []persistedSessionPID) {
	if len(records) == 0 {
		_ = os.Remove(path)
		return
	}
	encoded, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = atomicfile.Write(path, append(encoded, '\n'), 0o600)
}

// ListProcs snapshots active interactive sessions owned by this node.
func (m *SessionManager) ListProcs() []team.ManagedProcInfo {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	entries := make([]*managedInteractiveSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		if s != nil {
			entries = append(entries, s)
		}
	}
	m.mu.Unlock()

	out := make([]team.ManagedProcInfo, 0, len(entries))
	for _, s := range entries {
		s.mu.Lock()
		pid := s.pid
		startedAt := s.startedAt
		s.mu.Unlock()
		out = append(out, team.ManagedProcInfo{
			RunID:     s.id,
			RoleID:    s.threadID,
			Backend:   s.backend,
			PID:       pid,
			WorkDir:   s.workDir,
			StartedAt: startedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].RunID < out[j].RunID
	})
	return out
}

func (m *SessionManager) activeSessionPIDSet() map[int]bool {
	excluded := map[int]bool{os.Getpid(): true}
	if m == nil {
		return excluded
	}
	m.mu.Lock()
	entries := make([]*managedInteractiveSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		if s != nil {
			entries = append(entries, s)
		}
	}
	m.mu.Unlock()
	for _, s := range entries {
		s.mu.Lock()
		pid := s.pid
		s.mu.Unlock()
		if pid > 0 {
			excluded[pid] = true
		}
	}
	return excluded
}

// ReapOrphanedSessions cleans up stale interactive session subtrees left behind
// by previous ungraceful exits (both ledger-recorded PIDs and strictly-verified
// orphaned `codex app-server --listen=stdio://` subtrees).
func (m *SessionManager) ReapOrphanedSessions() int {
	if m == nil {
		return 0
	}
	procs, err := sessionProcessListFn()
	if err != nil {
		return 0
	}
	byPID := make(map[int]relayruntime.HostProcess, len(procs))
	for _, p := range procs {
		if p.PID > 0 {
			byPID[p.PID] = p
		}
	}
	protected := m.activeSessionPIDSet()
	reaped := map[int]bool{}
	reapedCount := 0

	// Phase 1: reap verified processes from persistent interactive-session-pids.json.
	ledgerPath := m.sessionPIDLedgerPath()
	var staleRecords []persistedSessionPID
	if ledgerPath != "" {
		m.pidLedgerMu.Lock()
		staleRecords = readPersistedSessionPIDs(ledgerPath)
		m.pidLedgerMu.Unlock()
	}

	var ledgerRoots []int
	for _, rec := range staleRecords {
		if rec.PID <= 0 || protected[rec.PID] {
			continue
		}
		proc, alive := byPID[rec.PID]
		if !alive {
			continue
		}
		if !rec.StartTime.IsZero() && !proc.StartTime.IsZero() {
			delta := proc.StartTime.Sub(rec.StartTime)
			if delta < -2*time.Second || delta > 2*time.Second {
				continue
			}
		}
		if proc.StartTime.IsZero() {
			continue
		}
		ledgerRoots = append(ledgerRoots, rec.PID)
	}

	if len(ledgerRoots) > 0 {
		treePIDs := relayruntime.ExpandProcessTreePIDs(procs, ledgerRoots)
		terminated := terminateVerifiedTreePIDs(treePIDs, byPID, protected, reaped)
		reapedCount += terminated
		if terminated > 0 {
			log.Printf("node: reaped %d orphaned interactive session process(es) from ledger", terminated)
		}
	}

	if ledgerPath != "" && len(staleRecords) > 0 {
		m.pidLedgerMu.Lock()
		current := readPersistedSessionPIDs(ledgerPath)
		kept := current[:0]
		for _, rec := range current {
			if rec.PID > 0 && protected[rec.PID] {
				kept = append(kept, rec)
			}
		}
		writePersistedSessionPIDs(ledgerPath, kept)
		m.pidLedgerMu.Unlock()
	}

	// Phase 2: strictly-verified pre-ledger orphaned private `codex app-server --listen=stdio://` subtrees.
	var orphanRoots []relayruntime.HostProcess
	var orphanRootPIDs []int
	for _, p := range procs {
		if p.PID <= 0 || protected[p.PID] || reaped[p.PID] {
			continue
		}
		if isOrphanedPrivateCodexAppServer(p, byPID) {
			orphanRoots = append(orphanRoots, p)
			orphanRootPIDs = append(orphanRootPIDs, p.PID)
		}
	}
	if len(orphanRootPIDs) > 0 {
		treePIDs := relayruntime.ExpandProcessTreePIDs(procs, orphanRootPIDs)
		terminated := terminateVerifiedTreePIDs(treePIDs, byPID, protected, reaped)
		reapedCount += terminated
		for _, root := range orphanRoots {
			if reaped[root.PID] {
				log.Printf("node: reaped orphaned codex app-server pid=%d ppid=%d cmd=%q", root.PID, root.PPID, processCommandLine(root))
			}
		}
	}

	return reapedCount
}

func terminateVerifiedTreePIDs(treePIDs map[int]bool, byPID map[int]relayruntime.HostProcess, protected, reaped map[int]bool) int {
	if len(treePIDs) == 0 {
		return 0
	}
	targets := make([]relayruntime.HostProcess, 0, len(treePIDs))
	for pid := range treePIDs {
		if pid <= 0 || protected[pid] || reaped[pid] {
			continue
		}
		proc, ok := byPID[pid]
		if !ok || proc.StartTime.IsZero() {
			continue
		}
		targets = append(targets, proc)
	}
	// Terminate newer/child processes before older parents when possible.
	sort.Slice(targets, func(i, j int) bool {
		if !targets[i].StartTime.Equal(targets[j].StartTime) {
			return targets[i].StartTime.After(targets[j].StartTime)
		}
		return targets[i].PID > targets[j].PID
	})

	count := 0
	for _, proc := range targets {
		if err := sessionTerminateVerifiedFn(relayruntime.ProcessTarget{
			PID:       proc.PID,
			StartTime: proc.StartTime,
		}, 3*time.Second); err == nil {
			reaped[proc.PID] = true
			count++
		}
	}
	return count
}

func processCommandLine(p relayruntime.HostProcess) string {
	if trimmed := strings.TrimSpace(p.CmdLine); trimmed != "" {
		return trimmed
	}
	if len(p.Args) > 0 {
		return strings.TrimSpace(strings.Join(p.Args, " "))
	}
	return strings.TrimSpace(p.ExePath)
}

func isOrphanedPrivateCodexAppServer(p relayruntime.HostProcess, byPID map[int]relayruntime.HostProcess) bool {
	if p.PID <= 0 || p.PID == os.Getpid() {
		return false
	}
	cmdLower := strings.ToLower(processCommandLine(p))
	if cmdLower == "" {
		return false
	}
	if !strings.Contains(cmdLower, "app-server") || !strings.Contains(cmdLower, "--listen=stdio://") {
		return false
	}
	if strings.Contains(cmdLower, "--managed-daemon") || strings.Contains(cmdLower, " daemon") || strings.Contains(cmdLower, " proxy") {
		return false
	}
	if p.PPID <= 1 {
		return true
	}
	parent, hasParent := byPID[p.PPID]
	if !hasParent {
		return true
	}
	return isSubreaperProcess(parent)
}

func isSubreaperProcess(parent relayruntime.HostProcess) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(parent.ExePath)))
	if base == "systemd" || base == "init" {
		return true
	}
	cmdLower := strings.ToLower(processCommandLine(parent))
	return strings.Contains(cmdLower, "systemd --user")
}

func inspectCodexThreadWriterLocks() []team.CodexWriterLockInfo {
	if runtime.GOOS != "linux" {
		return nil
	}
	procs, err := sessionProcessListFn()
	if err != nil {
		return nil
	}
	type lockKey struct {
		threadID string
		pid      int
	}
	seen := make(map[lockKey]struct{})
	var out []team.CodexWriterLockInfo
	for _, p := range procs {
		if p.PID <= 0 {
			continue
		}
		cmd := processCommandLine(p)
		cmdLower := strings.ToLower(cmd)
		exeLower := strings.ToLower(p.ExePath)
		if !strings.Contains(cmdLower, "codex") && !strings.Contains(exeLower, "codex") {
			continue
		}
		fdDir := filepath.Join("/proc", strconv.Itoa(p.PID), "fd")
		entries, readErr := os.ReadDir(fdDir)
		if readErr != nil {
			continue
		}
		isManagedDaemon := strings.Contains(cmdLower, "--managed-daemon")
		for _, ent := range entries {
			target, linkErr := os.Readlink(filepath.Join(fdDir, ent.Name()))
			if linkErr != nil {
				continue
			}
			if !strings.Contains(target, "/thread-writer-locks/") || !strings.HasSuffix(target, ".lock") {
				continue
			}
			base := filepath.Base(target)
			if base == ".coordination.lock" {
				continue
			}
			threadID := strings.TrimSuffix(base, ".lock")
			if threadID == "" {
				continue
			}
			key := lockKey{threadID: threadID, pid: p.PID}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, team.CodexWriterLockInfo{
				ThreadID:        threadID,
				PID:             p.PID,
				PPID:            p.PPID,
				CmdLine:         cmd,
				IsManagedDaemon: isManagedDaemon,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ThreadID != out[j].ThreadID {
			return out[i].ThreadID < out[j].ThreadID
		}
		return out[i].PID < out[j].PID
	})
	return out
}
