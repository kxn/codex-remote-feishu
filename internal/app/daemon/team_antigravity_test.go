package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestAntigravityTeamCarrierLaunchAndCommandIntentMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     tmpDir,
		PollInterval: 20 * time.Millisecond,
		StopTimeout:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	var launches []relayruntime.HeadlessLaunchOptions
	app.startHeadless = func(opts relayruntime.HeadlessLaunchOptions) (int, error) {
		launches = append(launches, opts)
		go tr.Carrier.OnCarrierHello(context.Background(), relayws.ConnectionMeta{ConnectionID: uint64(100 + len(launches))}, agentproto.Hello{
			Instance: agentproto.InstanceHello{InstanceID: opts.InstanceID, Backend: agentproto.BackendAntigravity},
		})
		return 5500 + len(launches), nil
	}

	workDir := filepath.Join(tmpDir, "ws")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	pid, err := tr.Carrier.Launch(ctx, team.CarrierLaunchRequest{
		RunID:          "run-agy-1",
		ProjectID:      "proj-agy",
		RoleID:         "eng-agy",
		InstanceID:     "team-proj-eng-agy-1",
		Backend:        agentproto.BackendAntigravity,
		ModelProfile:   "gemini-4-neon",
		StandingPrompt: "Always check tests.",
		WorktreePath:   workDir,
	})
	if err != nil || pid != 5501 {
		t.Fatalf("Launch explicit model = pid=%d err=%v", pid, err)
	}
	first := launches[0]
	if first.LaunchMode != relayruntime.HeadlessLaunchModeAntigravityACP {
		t.Fatalf("LaunchMode = %q, want %q", first.LaunchMode, relayruntime.HeadlessLaunchModeAntigravityACP)
	}
	if got := envLookup(first.Env, config.AntigravityRuntimeAccessModeEnv); got != agentproto.AccessModeFullAccess {
		t.Fatalf("access mode env = %q, want full_access", got)
	}
	if got := envLookup(first.Env, config.AntigravityModelEnv); got != "gemini-4-neon" {
		t.Fatalf("model env = %q, want gemini-4-neon", got)
	}
	if got := envLookup(first.Env, config.AntigravityAppendSystemPromptEnv); !strings.Contains(got, "Always check tests.") {
		t.Fatalf("append system prompt env = %q", got)
	}

	_, err = tr.Carrier.Launch(ctx, team.CarrierLaunchRequest{
		RunID:        "run-agy-2",
		ProjectID:    "proj-agy",
		RoleID:       "lead-agy",
		InstanceID:   "team-proj-lead-agy-2",
		Backend:      agentproto.BackendAntigravity,
		ModelProfile: "default",
		WorktreePath: workDir,
	})
	if err != nil {
		t.Fatalf("Launch default model: %v", err)
	}
	if got := envLookup(launches[1].Env, config.AntigravityModelEnv); got != "" {
		t.Fatalf("default modelProfile should not set %s, got %q", config.AntigravityModelEnv, got)
	}

	// Verify observeItemCommandIntent extracts teamctl send intent from ACP metadata["command"].
	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:      "eng-agy",
		Name:    "Engineer",
		Backend: string(agentproto.BackendAntigravity),
	}); err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}
	proj, err := tr.Store.CreateProject(ctx, team.Project{
		Name:         "P",
		ChatID:       "chat-agy",
		LeaderRoleID: "eng-agy",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	run, err := tr.Store.CreateRun(ctx, team.AgentRun{
		ID:                "run-agy-intent-1",
		ProjectID:         proj.ID,
		RoleID:            "eng-agy",
		CarrierInstanceID: "team-proj-eng-agy-1",
		Status:            team.RunRunning,
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	tr.Carrier.mu.Lock()
	tr.Carrier.slots["team-proj-eng-agy-1"].runID = run.ID
	tr.Carrier.mu.Unlock()
	tr.Carrier.observeItemCommandIntent(ctx, 101, "team-proj-eng-agy-1", tr.Coordinator, agentproto.Event{
		Kind:     agentproto.EventItemStarted,
		ItemKind: "command_execution",
		Metadata: map[string]any{"command": "teamctl msg send --to leader --body done"},
	})
	if _, ok := defaultWarmIdleTTLMap()[agentproto.BackendAntigravity]; !ok {
		t.Fatal("expected BackendAntigravity in defaultWarmIdleTTLMap")
	}
}

func TestAntigravityFatalBootErrorsTripCrashBreakerOnFirstFailure(t *testing.T) {
	cases := []struct {
		name      string
		roleID    string
		event     agentproto.Event
		wantCode  string
		wantMatch string
	}{
		{
			name:   "system error model unavailable",
			roleID: "role-bad-model",
			event: agentproto.Event{
				Kind:     agentproto.EventSystemError,
				ThreadID: "agy-ses-bad-model",
				Problem: &agentproto.ErrorInfo{
					Code:    "antigravity_model_unavailable",
					Message: `Antigravity model "missing-model" is not available`,
				},
			},
			wantCode:  "antigravity_model_unavailable",
			wantMatch: "antigravity_model_unavailable",
		},
		{
			name:   "system error auth required",
			roleID: "role-no-auth",
			event: agentproto.Event{
				Kind:     agentproto.EventSystemError,
				ThreadID: "agy-ses-no-auth",
				Problem: &agentproto.ErrorInfo{
					Code:    "antigravity_auth_required",
					Message: "Antigravity CLI 尚未登录（Authentication required）。",
				},
			},
			wantCode:  "antigravity_auth_required",
			wantMatch: "antigravity_auth_required",
		},
		{
			name:   "turn completed failed auth required",
			roleID: "role-turn-auth",
			event: agentproto.Event{
				Kind:     agentproto.EventTurnCompleted,
				ThreadID: "agy-ses-turn-auth",
				Status:   "failed",
				Problem: &agentproto.ErrorInfo{
					Code:    "antigravity_auth_required",
					Message: "Antigravity CLI 尚未登录（Authentication required）。",
				},
			},
			wantCode:  "antigravity_auth_required",
			wantMatch: "antigravity_auth_required",
		},
	}

	tmpDir := t.TempDir()
	app := New(":0", ":0", &teamTestGateway{}, agentproto.ServerIdentity{})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{
		StateDir:     tmpDir,
		PollInterval: 20 * time.Millisecond,
		StopTimeout:  200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	defer app.closeTeamRuntime()

	ctx := context.Background()
	proj, err := tr.Store.CreateProject(ctx, team.Project{
		Name:   "FatalBoot",
		ChatID: "chat-fatal-boot",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tr.Store.UpsertRole(ctx, team.Role{
				ID:      tc.roleID,
				Name:    tc.roleID,
				Backend: string(agentproto.BackendAntigravity),
			}); err != nil {
				t.Fatalf("UpsertRole: %v", err)
			}
			instanceID := "inst-" + tc.roleID
			run, err := tr.Store.CreateRun(ctx, team.AgentRun{
				ID:                "run-" + tc.roleID,
				ProjectID:         proj.ID,
				RoleID:            tc.roleID,
				CarrierInstanceID: instanceID,
				Status:            team.RunRunning,
				StartedAt:         time.Now().UTC(),
			})
			if err != nil {
				t.Fatalf("CreateRun: %v", err)
			}
			connID := uint64(300 + i)
			tr.Carrier.mu.Lock()
			tr.Carrier.slots[instanceID] = &teamCarrierSlot{
				instanceID:        instanceID,
				carrierInstanceID: instanceID,
				projectID:         proj.ID,
				roleID:            tc.roleID,
				runID:             run.ID,
				backend:           agentproto.BackendAntigravity,
				connID:            connID,
			}
			tr.Carrier.carrierSlots[instanceID] = tr.Carrier.slots[instanceID]
			tr.Carrier.mu.Unlock()

			tr.Carrier.OnCarrierEvents(ctx, relayws.ConnectionMeta{ConnectionID: connID}, instanceID, []agentproto.Event{tc.event})

			blocked, reason := tr.Coordinator.CrashBreaker().IsBlocked(proj.ID, tc.roleID)
			if !blocked || !strings.Contains(reason, tc.wantMatch) {
				t.Fatalf("expected immediate crash breaker block containing %q, got blocked=%v reason=%q", tc.wantMatch, blocked, reason)
			}
			gotRun, err := tr.Store.GetRun(ctx, run.ID)
			if err != nil {
				t.Fatalf("GetRun: %v", err)
			}
			if gotRun.Status != team.RunFailed || !strings.Contains(gotRun.ExitReason, tc.wantCode) {
				t.Fatalf("expected RunFailed with code %q, got status=%s exitReason=%q", tc.wantCode, gotRun.Status, gotRun.ExitReason)
			}
		})
	}
}
