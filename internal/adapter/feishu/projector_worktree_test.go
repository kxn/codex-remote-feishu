package feishu

import (
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func TestProjectorSkipsWorktreeProbeForRemoteFinalTurnSummary(t *testing.T) {
	var calls []string
	projector := &Projector{
		readGitWorktree: func(cwd string) *gitWorktreeSummary {
			calls = append(calls, cwd)
			return &gitWorktreeSummary{
				Branch:        "main",
				Dirty:         true,
				ModifiedCount: 1,
				Files:         []string{"README.md"},
			}
		},
	}

	remoteByFlag := &control.FinalTurnSummary{
		Elapsed:   2 * time.Second,
		ThreadCWD: "/unwrapped/remote/repo",
		IsRemote:  true,
	}
	if line := projector.formatFinalWorktreeSummaryLine(remoteByFlag); line != "" {
		t.Fatalf("expected empty worktree line when IsRemote=true, got %q", line)
	}
	if len(calls) != 0 {
		t.Fatalf("expected zero readGitWorktree calls when IsRemote=true, got %v", calls)
	}

	remoteByNodeID := &control.FinalTurnSummary{
		Elapsed:   2 * time.Second,
		ThreadCWD: "/unwrapped/remote/repo",
		NodeID:    "mac-01",
	}
	if line := projector.formatFinalWorktreeSummaryLine(remoteByNodeID); line != "" {
		t.Fatalf("expected empty worktree line when NodeID=mac-01, got %q", line)
	}
	if len(calls) != 0 {
		t.Fatalf("expected zero readGitWorktree calls when NodeID=mac-01, got %v", calls)
	}

	remoteByKey := &control.FinalTurnSummary{
		Elapsed:   2 * time.Second,
		ThreadCWD: "node:win-01|C:/repos/app",
	}
	if line := projector.formatFinalWorktreeSummaryLine(remoteByKey); line != "" {
		t.Fatalf("expected empty worktree line for remote ThreadCWD key, got %q", line)
	}
	if len(calls) != 0 {
		t.Fatalf("expected zero readGitWorktree calls for remote ThreadCWD key, got %v", calls)
	}

	localSummary := &control.FinalTurnSummary{
		Elapsed:   2 * time.Second,
		ThreadCWD: "/local/repo",
		NodeID:    "node:local",
		IsRemote:  false,
	}
	if line := projector.formatFinalWorktreeSummaryLine(localSummary); line == "" {
		t.Fatal("expected worktree summary line for local turn")
	}
	if len(calls) != 1 || calls[0] != "/local/repo" {
		t.Fatalf("expected single readGitWorktree call for /local/repo, got %v", calls)
	}

	if got := inspectGitWorktreeSummary("node:mac-01|/tmp/remote"); got != nil {
		t.Fatalf("expected inspectGitWorktreeSummary on remote key to return nil, got %+v", got)
	}
}
