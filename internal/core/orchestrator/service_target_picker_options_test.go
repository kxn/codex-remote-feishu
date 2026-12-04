package orchestrator

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/testutil"
)

func TestTargetPickerExcludesInternalTeamWorkspacePaths(t *testing.T) {
	now := time.Date(2026, 4, 14, 15, 51, 45, 0, time.UTC)
	svc := newServiceForTest(&now)
	regularWorkspace := filepath.Join(t.TempDir(), "regular-repo")
	teamWorktree := filepath.Join(t.TempDir(), "state", "team-worktrees", "proj_1", "role_abc")
	teamWorkspace := filepath.Join(t.TempDir(), "state", "team-workspaces", "proj_2", "role_lead")
	teamHomeWS := filepath.Join(t.TempDir(), "state", "team-homes", "role_abc", "workspace")
	for _, dir := range []string{regularWorkspace, teamWorktree, teamWorkspace, teamHomeWS} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-regular",
		DisplayName:   "regular",
		WorkspaceRoot: regularWorkspace,
		WorkspaceKey:  regularWorkspace,
		ShortName:     "regular",
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-team-wt",
		DisplayName:   "role_abc",
		WorkspaceRoot: teamWorktree,
		WorkspaceKey:  teamWorktree,
		ShortName:     "role_abc",
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-team-ws",
		DisplayName:   "role_lead",
		WorkspaceRoot: teamWorkspace,
		WorkspaceKey:  teamWorkspace,
		ShortName:     "role_lead",
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})
	svc.UpsertInstance(&state.InstanceRecord{
		InstanceID:    "inst-team-home",
		DisplayName:   "role_home",
		WorkspaceRoot: teamHomeWS,
		WorkspaceKey:  teamHomeWS,
		ShortName:     "role_home",
		Online:        true,
		Threads:       map[string]*state.ThreadRecord{},
	})

	view := singleTargetPickerEvent(t, svc.ApplySurfaceAction(control.Action{
		Kind:             control.ActionListInstances,
		SurfaceSessionID: "surface-free-1",
		ChatID:           "chat-free-1",
		ActorUserID:      "user-1",
	}))
	if len(view.WorkspaceOptions) != 1 {
		t.Fatalf("expected only regular workspace option (team worktrees/homes excluded), got %#v", view.WorkspaceOptions)
	}
	if !testutil.SamePath(view.WorkspaceOptions[0].Value, regularWorkspace) {
		t.Fatalf("expected regular workspace option, got %#v", view.WorkspaceOptions)
	}
}
