package node

import (
	"path/filepath"
	"testing"
	"time"

	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestIsOrphanedPrivateCodexAppServer(t *testing.T) {
	liveParent := relayruntime.HostProcess{
		PID:     4200,
		ExePath: "/usr/local/bin/codex-remote",
		CmdLine: "/usr/local/bin/codex-remote node run",
	}
	systemdUserParent := relayruntime.HostProcess{
		PID:     1517,
		ExePath: "/usr/lib/systemd/systemd",
		CmdLine: "/lib/systemd/systemd --user",
	}
	byPID := map[int]relayruntime.HostProcess{
		liveParent.PID:        liveParent,
		systemdUserParent.PID: systemdUserParent,
	}

	cases := []struct {
		name string
		proc relayruntime.HostProcess
		want bool
	}{
		{
			name: "orphan_under_pid1",
			proc: relayruntime.HostProcess{
				PID:     5001,
				PPID:    1,
				CmdLine: "/usr/bin/codex app-server --listen=stdio:// -c mcp_servers.codex_remote_feishu.url=http://127.0.0.1:9502",
			},
			want: true,
		},
		{
			name: "orphan_under_systemd_user_subreaper",
			proc: relayruntime.HostProcess{
				PID:     5002,
				PPID:    1517,
				CmdLine: "codex app-server --listen=stdio://",
			},
			want: true,
		},
		{
			name: "managed_daemon_excluded",
			proc: relayruntime.HostProcess{
				PID:     5003,
				PPID:    1,
				CmdLine: "/opt/codex/packages/app-server-daemon/bin/codex app-server --listen unix:// --managed-daemon",
			},
			want: false,
		},
		{
			name: "daemon_proxy_excluded",
			proc: relayruntime.HostProcess{
				PID:     5004,
				PPID:    1,
				CmdLine: "/usr/bin/codex app-server proxy",
			},
			want: false,
		},
		{
			name: "live_node_parent_excluded",
			proc: relayruntime.HostProcess{
				PID:     5005,
				PPID:    4200,
				CmdLine: "/usr/bin/codex app-server --listen=stdio://",
			},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isOrphanedPrivateCodexAppServer(tc.proc, byPID); got != tc.want {
				t.Fatalf("isOrphanedPrivateCodexAppServer(%+v) = %v, want %v", tc.proc, got, tc.want)
			}
		})
	}
}

func TestReapOrphanedSessionsLedgerAndPreLedgerSubtrees(t *testing.T) {
	origListFn := sessionProcessListFn
	origTermFn := sessionTerminateVerifiedFn
	t.Cleanup(func() {
		sessionProcessListFn = origListFn
		sessionTerminateVerifiedFn = origTermFn
	})

	t0 := time.Date(2026, 12, 12, 22, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	mgr := NewSessionManager(NodeConfig{NodeID: "edge-reap", StateDir: stateDir}, nil, SessionCallbacks{})

	// Seed a stale ledger entry representing an old session wrapper PID before restart.
	staleEntry := &managedInteractiveSession{
		id:        "inst-stale-1",
		backend:   "codex",
		threadID:  "thread-stale",
		workDir:   stateDir,
		startedAt: t0,
	}
	activeEntry := &managedInteractiveSession{
		id:        "inst-active-1",
		backend:   "codex",
		threadID:  "thread-active",
		workDir:   stateDir,
		pid:       7001,
		startedAt: t0.Add(2 * time.Minute),
	}
	mgr.mu.Lock()
	mgr.sessions[activeEntry.id] = activeEntry
	mgr.mu.Unlock()

	procs := []relayruntime.HostProcess{
		{PID: 1517, PPID: 1, StartTime: t0.Add(-time.Hour), ExePath: "/usr/lib/systemd/systemd", CmdLine: "/lib/systemd/systemd --user"},
		// Phase 1 ledger subtree (wrapper 6001 + child codex 6002).
		{PID: 6001, PPID: 1, StartTime: t0, ExePath: "/usr/bin/codex-remote", CmdLine: "codex-remote app-server"},
		{PID: 6002, PPID: 6001, StartTime: t0.Add(time.Second), ExePath: "/usr/bin/codex", CmdLine: "codex app-server --listen=stdio://"},
		// Phase 2 pre-ledger orphan subtree (codex 6101 under systemd --user + child helper 6102).
		{PID: 6101, PPID: 1517, StartTime: t0.Add(10 * time.Second), ExePath: "/usr/bin/codex", CmdLine: "/usr/bin/codex app-server --listen=stdio://"},
		{PID: 6102, PPID: 6101, StartTime: t0.Add(11 * time.Second), ExePath: "/usr/bin/node", CmdLine: "mcp-helper"},
		// Untouched managed daemon + live session.
		{PID: 6201, PPID: 1, StartTime: t0.Add(-5 * time.Minute), ExePath: "/usr/bin/codex", CmdLine: "codex app-server --listen unix:// --managed-daemon"},
		{PID: 7001, PPID: 1517, StartTime: t0.Add(2 * time.Minute), ExePath: "/usr/bin/codex", CmdLine: "codex app-server --listen=stdio://"},
	}

	sessionProcessListFn = func() ([]relayruntime.HostProcess, error) {
		return procs, nil
	}
	mgr.recordSessionPID(staleEntry, 6001)

	var terminatedPIDs []int
	sessionTerminateVerifiedFn = func(target relayruntime.ProcessTarget, _ time.Duration) error {
		terminatedPIDs = append(terminatedPIDs, target.PID)
		return nil
	}

	reaped := mgr.ReapOrphanedSessions()
	if reaped != 4 {
		t.Fatalf("expected 4 reaped processes (6001, 6002, 6101, 6102), got %d (%v)", reaped, terminatedPIDs)
	}

	seen := map[int]bool{}
	for _, pid := range terminatedPIDs {
		seen[pid] = true
	}
	for _, want := range []int{6001, 6002, 6101, 6102} {
		if !seen[want] {
			t.Fatalf("expected PID %d to be terminated, terminated=%v", want, terminatedPIDs)
		}
	}
	for _, untouched := range []int{6201, 7001, 1517} {
		if seen[untouched] {
			t.Fatalf("did not expect PID %d to be terminated, terminated=%v", untouched, terminatedPIDs)
		}
	}

	// Verify active sessions show up in ListProcs and stale ledger was cleared.
	listed := mgr.ListProcs()
	if len(listed) != 1 || listed[0].RunID != "inst-active-1" || listed[0].PID != 7001 {
		t.Fatalf("unexpected ListProcs output: %+v", listed)
	}
	if left := readPersistedSessionPIDs(filepath.Join(stateDir, interactiveSessionPIDLedgerName)); len(left) != 0 {
		t.Fatalf("expected stale ledger cleared, got %+v", left)
	}
}
