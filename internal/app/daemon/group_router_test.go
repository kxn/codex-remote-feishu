package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/feishufacts"
	"github.com/kxn/codex-remote-feishu/internal/app/daemon/surfaceresume"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

type recordingGroupHandler struct {
	calls atomic.Int32
	last  control.Action
}

func (h *recordingGroupHandler) HandleGroupAction(_ context.Context, action control.Action) *feishu.ActionResult {
	h.calls.Add(1)
	h.last = action
	return &feishu.ActionResult{
		ReplaceCurrentCard: &feishu.Operation{Kind: feishu.OperationSendText, Text: "group-handled"},
	}
}

func TestGroupRouterDispatchesGroupAndBotAddedOutsideAppLock(t *testing.T) {
	t.Parallel()

	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	handler := &recordingGroupHandler{}
	app.SetGroupActionHandler(handler)

	// Hold a.mu while dispatching group actions to prove group routing does not acquire a.mu.
	app.mu.Lock()
	defer app.mu.Unlock()

	chatRes := app.handleAction(context.Background(), control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "main",
		SurfaceSessionID: "feishu:main:chat:oc_group1",
		ChatID:           "oc_group1",
		ActorUserID:      "ou_user1",
		Text:             "hello team",
	})
	if chatRes == nil || chatRes.ReplaceCurrentCard == nil || chatRes.ReplaceCurrentCard.Text != "group-handled" {
		t.Fatalf("expected group handler result for chat action, got %#v", chatRes)
	}
	if handler.calls.Load() != 1 || handler.last.SurfaceSessionID != "feishu:main:chat:oc_group1" {
		t.Fatalf("unexpected group handler state: calls=%d last=%#v", handler.calls.Load(), handler.last)
	}

	addedRes := app.handleAction(context.Background(), control.Action{
		Kind:        control.ActionFeishuBotAddedToGroup,
		GatewayID:   "main",
		ChatID:      "oc_group2",
		ActorUserID: "ou_user1",
	})
	if addedRes == nil || handler.calls.Load() != 2 || handler.last.Kind != control.ActionFeishuBotAddedToGroup {
		t.Fatalf("expected bot-added action to route through group handler, calls=%d last=%#v", handler.calls.Load(), handler.last)
	}
}

func TestGroupRouterLeavesP2PPrivateChatOnDirectPipeline(t *testing.T) {
	t.Parallel()

	gateway := &recordingGateway{}
	app := New(":0", ":0", gateway, agentproto.ServerIdentity{})
	handler := &recordingGroupHandler{}
	app.SetGroupActionHandler(handler)

	action := control.Action{
		Kind:             control.ActionShowCommandHelp,
		GatewayID:        "main",
		SurfaceSessionID: "feishu:main:user:ou_p2p1",
		ChatID:           "oc_p2p1",
		ActorUserID:      "ou_p2p1",
		Text:             "/help",
	}
	if isGroupAction(action) {
		t.Fatal("expected p2p action not to classify as group action")
	}
	_ = app.handleAction(context.Background(), action)
	if handler.calls.Load() != 0 {
		t.Fatalf("p2p action unexpectedly dispatched to group handler: calls=%d", handler.calls.Load())
	}
	if app.service.Surface("feishu:main:user:ou_p2p1") == nil {
		t.Fatal("expected p2p action to materialize on direct single-chat service")
	}
}

type groupRouterTestGateway struct {
	teamTestGateway
	chatInfo feishu.ChatInfo
}

func (g *groupRouterTestGateway) ReadChatInfo(_ context.Context, _ feishu.ChatInfoRequest) (feishu.ChatInfo, error) {
	return g.chatInfo, nil
}

func setupGroupRouterTeamTestApp(t *testing.T, gw *groupRouterTestGateway) (*App, *TeamRuntime) {
	t.Helper()
	stateDir := evalSymlinkForTest(t, t.TempDir())
	configPath := filepath.Join(evalSymlinkForTest(t, t.TempDir()), "config.json")
	cfg := config.DefaultAppConfig()

	app := New(":0", ":0", gw, agentproto.ServerIdentity{StartedAt: time.Now().UTC()})
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		Paths: relayruntime.Paths{StateDir: stateDir, LogsDir: stateDir},
	})
	installStubBackendsForTeamTest(t, app)
	app.ConfigureAdmin(AdminRuntimeOptions{
		ConfigPath: configPath,
		LoadConfig: func() (config.LoadedAppConfig, error) {
			return config.LoadedAppConfig{Path: configPath, Config: cfg}, nil
		},
	})
	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	t.Cleanup(app.closeTeamRuntime)
	return app, tr
}

func TestGroupRouterUnboundBotFallsThroughToFreeGroupRoomMode(t *testing.T) {
	gw := &groupRouterTestGateway{chatInfo: feishu.ChatInfo{ChatMode: "group", BotCount: 1}}
	app, tr := setupGroupRouterTeamTestApp(t, gw)
	ctx := context.Background()

	seedPrimaryBootstrapFacts(t, app, "gw-free", []feishufacts.ScopeStatus{
		{ScopeName: "im:chat:readonly", ScopeType: "tenant", GrantStatus: 1},
	})
	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:        "role-leader",
		Name:      "Leader",
		IsLeader:  true,
		Backend:   "codex",
		GatewayID: "gw-leader",
	}); err != nil {
		t.Fatal(err)
	}

	app.HandleGatewayAction(ctx, botAddedAction("gw-free", "oc_free"))

	if _, err := tr.Store.GetProjectByChatID(ctx, "oc_free"); !errors.Is(err, team.ErrNotFound) {
		t.Fatalf("expected no Team project for unbound free group, got err=%v", err)
	}
	if got := app.feishuPrimaryGatewayForChat("oc_free"); got != "gw-free" {
		t.Fatalf("feishuPrimaryGatewayForChat(oc_free) = %q, want gw-free (not gw-leader)", got)
	}

	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionShowCommandHelp,
		GatewayID:        "gw-free",
		SurfaceSessionID: "feishu:gw-free:chat:oc_free",
		ChatID:           "oc_free",
		ActorUserID:      "ou_user1",
		Text:             "/help",
	})
	if app.service.Surface("feishu:gw-free:chat:oc_free") == nil {
		t.Fatal("expected unbound free group action to materialize free surface")
	}
	if _, err := tr.Store.GetProjectByChatID(ctx, "oc_free"); !errors.Is(err, team.ErrNotFound) {
		t.Fatalf("expected still no Team project after /help, got err=%v", err)
	}
}

func TestGroupRouterExistingTeamProjectRejectsUnboundBot(t *testing.T) {
	gw := &groupRouterTestGateway{chatInfo: feishu.ChatInfo{ChatMode: "group", BotCount: 1}}
	app, tr := setupGroupRouterTeamTestApp(t, gw)
	ctx := context.Background()

	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:        "role-leader",
		Name:      "TechLead",
		IsLeader:  true,
		Backend:   "codex",
		GatewayID: "gw-leader",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Store.CreateProject(ctx, team.Project{
		ID:           "proj-team",
		Name:         "TeamProject",
		ChatID:       "oc_team",
		LeaderRoleID: "role-leader",
		Status:       team.ProjectActive,
	}); err != nil {
		t.Fatal(err)
	}

	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-free",
		SurfaceSessionID: "feishu:gw-free:chat:oc_team",
		ChatID:           "oc_team",
		ActorUserID:      "ou_user1",
		MessageID:        "om_msg1",
		Text:             "hello",
	})
	_ = app.HandleGatewayAction(ctx, botAddedAction("gw-free", "oc_team"))

	if app.service.Surface("feishu:gw-free:chat:oc_team") != nil {
		t.Fatal("unbound bot must not create free surface inside existing team project group")
	}
	if got := app.feishuPrimaryGatewayForChat("oc_team"); got != "gw-leader" {
		t.Fatalf("feishuPrimaryGatewayForChat(oc_team) = %q, want gw-leader", got)
	}
	opsBeforePassive := len(gw.snapshotOps())
	if opsBeforePassive < 2 {
		t.Fatalf("expected warning cards for unbound text and bot_added in team group, got %d ops", opsBeforePassive)
	}
	for _, op := range gw.snapshotOps() {
		if op.Kind != feishu.OperationSendCard || !strings.Contains(op.CardTitle, "AI 团队协作模式") {
			t.Fatalf("unexpected operation for unbound bot in team group: %#v", op)
		}
	}

	// Passive reaction and bot-sender echoes must not emit extra warning cards.
	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionReactionCreated,
		GatewayID:        "gw-free",
		SurfaceSessionID: "feishu:gw-free:chat:oc_team",
		ChatID:           "oc_team",
		ActorUserID:      "ou_user1",
	})
	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-free",
		SurfaceSessionID: "feishu:gw-free:chat:oc_team",
		ChatID:           "oc_team",
		ActorUserID:      "ou_other_bot",
		Inbound:          &control.ActionInboundMeta{SenderType: "app"},
		Text:             "bot echo",
	})
	if got := len(gw.snapshotOps()); got != opsBeforePassive {
		t.Fatalf("expected passive reaction and bot echo suppressed, ops went from %d to %d", opsBeforePassive, got)
	}
}

func TestGroupRouterOptionA1MixedGroupConflictAndRollback(t *testing.T) {
	gw := &groupRouterTestGateway{}
	app, tr := setupGroupRouterTeamTestApp(t, gw)
	ctx := context.Background()

	// Seed active free mixed group oc_mixed with WorkspaceKey, PrimaryGatewayID=gw-a, and both gw-a and gw-b surfaces.
	app.mu.Lock()
	app.service.MaterializeFeishuRoomState([]state.FeishuRoomStateRecord{{
		RoomID:           "feishu:chat:oc_mixed",
		ChatID:           "oc_mixed",
		WorkspaceKey:     "/var/workspaces/mixed",
		PrimaryGatewayID: "gw-a",
	}})
	_ = app.surfaceResumeRuntime.store.Put(surfaceresume.Entry{
		SurfaceSessionID:   "feishu:gw-a:chat:oc_mixed",
		GatewayID:          "gw-a",
		ChatID:             "oc_mixed",
		ResumeWorkspaceKey: "/var/workspaces/mixed",
	})
	_ = app.surfaceResumeRuntime.store.Put(surfaceresume.Entry{
		SurfaceSessionID:   "feishu:gw-b:chat:oc_mixed",
		GatewayID:          "gw-b",
		ChatID:             "oc_mixed",
		ResumeWorkspaceKey: "/var/workspaces/mixed",
	})
	app.materializeSurfaceResumeStateLocked()
	_ = app.syncFeishuRoomStateLocked()
	app.mu.Unlock()

	// Bind gw-a to a Team Leader role (first triggers 409 cutover confirmation, then succeeds on confirm).
	rec409 := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "LeaderA",
		"isLeader": true,
		"backend": "codex",
		"gatewayId": "gw-a"
	}`)
	if rec409.Code != http.StatusConflict {
		t.Fatalf("expected 409 cutover prompt, got %d (%s)", rec409.Code, rec409.Body.String())
	}
	rec200 := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "LeaderA",
		"isLeader": true,
		"backend": "codex",
		"gatewayId": "gw-a",
		"confirmResetSingleChat": true
	}`)
	if rec200.Code != http.StatusOK {
		t.Fatalf("expected 200 bind role, got %d (%s)", rec200.Code, rec200.Body.String())
	}
	var roleResp adminTeamRoleResponse
	_ = json.Unmarshal(rec200.Body.Bytes(), &roleResp)
	roleID := roleResp.Role.ID

	// Default leader must NOT hijack unmentioned chatter in oc_mixed.
	if got := app.feishuPrimaryGatewayForChat("oc_mixed"); got != "" {
		t.Fatalf("feishuPrimaryGatewayForChat(oc_mixed) = %q, want empty while free group state exists", got)
	}

	// Mentioning bound gw-a in oc_mixed hits Option A1 protection: refuses Team Project and preserves free room state.
	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-a",
		SurfaceSessionID: "feishu:gw-a:chat:oc_mixed",
		ChatID:           "oc_mixed",
		ActorUserID:      "ou_user1",
		MessageID:        "om_mixed_1",
		Text:             "start team task",
	})
	if _, err := tr.Store.GetProjectByChatID(ctx, "oc_mixed"); !errors.Is(err, team.ErrNotFound) {
		t.Fatalf("expected Option A1 to prevent Team project creation on oc_mixed, got err=%v", err)
	}
	ops := gw.snapshotOps()
	foundA1Notice := false
	for _, op := range ops {
		if op.Kind == feishu.OperationSendCard && strings.Contains(op.CardTitle, "存在自由群会话") {
			foundA1Notice = true
			break
		}
	}
	if !foundA1Notice {
		t.Fatalf("expected Option A1 conflict warning card, got ops=%#v", ops)
	}

	// Unbound gw-b continues operating normally in free group room mode.
	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "gw-b",
		SurfaceSessionID: "feishu:gw-b:chat:oc_mixed",
		ChatID:           "oc_mixed",
		ActorUserID:      "ou_user1",
	})
	if app.service.Surface("feishu:gw-b:chat:oc_mixed") == nil {
		t.Fatal("expected gw-b free surface to remain active")
	}

	// Rollback path 1: unbind gw-a from Role -> gw-a immediately works in oc_mixed free room mode and inherits WorkspaceKey.
	recUnbind := doAdminTeamRequest(app, http.MethodPut, "/api/admin/team/roles/"+roleID, `{
		"name": "LeaderA",
		"isLeader": true,
		"backend": "codex",
		"gatewayId": ""
	}`)
	if recUnbind.Code != http.StatusOK {
		t.Fatalf("expected 200 unbind role, got %d (%s)", recUnbind.Code, recUnbind.Body.String())
	}
	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "gw-a",
		SurfaceSessionID: "feishu:gw-a:chat:oc_mixed",
		ChatID:           "oc_mixed",
		ActorUserID:      "ou_user1",
	})
	if app.service.Surface("feishu:gw-a:chat:oc_mixed") == nil {
		t.Fatal("expected unbound gw-a to rejoin free group room mode after unbind")
	}
	rooms := app.service.FeishuRoomState()
	if len(rooms) != 1 || rooms[0].WorkspaceKey != "/var/workspaces/mixed" {
		t.Fatalf("expected room WorkspaceKey preserved after rollback, got %#v", rooms)
	}

	// Rollback path 2: re-bind gw-a, then delete Role -> gw-a seamlessly returns to free group room mode again.
	recRebind := doAdminTeamRequest(app, http.MethodPut, "/api/admin/team/roles/"+roleID, `{
		"name": "LeaderA",
		"isLeader": true,
		"backend": "codex",
		"gatewayId": "gw-a",
		"confirmResetSingleChat": true
	}`)
	if recRebind.Code != http.StatusOK {
		t.Fatalf("expected 200 rebind role, got %d (%s)", recRebind.Code, recRebind.Body.String())
	}
	recDel := doAdminTeamRequest(app, http.MethodDelete, "/api/admin/team/roles/"+roleID, "")
	if recDel.Code != http.StatusOK {
		t.Fatalf("expected 200 delete role, got %d (%s)", recDel.Code, recDel.Body.String())
	}
	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "gw-a",
		SurfaceSessionID: "feishu:gw-a:chat:oc_mixed",
		ChatID:           "oc_mixed",
		ActorUserID:      "ou_user1",
	})
	if app.service.Surface("feishu:gw-a:chat:oc_mixed") == nil {
		t.Fatal("expected gw-a to rejoin free group room mode after role deletion")
	}
}

func TestGroupRouterSoloEmptyGroupTransitionsCleanlyAfterBind(t *testing.T) {
	gw := &groupRouterTestGateway{chatInfo: feishu.ChatInfo{ChatMode: "group", BotCount: 1}}
	app, tr := setupGroupRouterTeamTestApp(t, gw)
	ctx := context.Background()

	seedPrimaryBootstrapFacts(t, app, "gw-a", []feishufacts.ScopeStatus{
		{ScopeName: "im:chat:readonly", ScopeType: "tenant", GrantStatus: 1},
	})
	app.HandleGatewayAction(ctx, botAddedAction("gw-a", "oc_empty"))
	if got := app.feishuPrimaryGatewayForChat("oc_empty"); got != "gw-a" {
		t.Fatalf("initial free auto-primary = %q, want gw-a", got)
	}

	// Zero-session bind must succeed without 409 and clear orphan PrimaryGatewayID.
	recBind := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "LeaderA",
		"isLeader": true,
		"backend": "codex",
		"gatewayId": "gw-a"
	}`)
	if recBind.Code != http.StatusOK {
		t.Fatalf("expected 200 zero-session role bind, got %d (%s)", recBind.Code, recBind.Body.String())
	}
	if rooms := app.service.FeishuRoomState(); len(rooms) != 0 {
		t.Fatalf("expected orphan empty-room primary cleared on bind, got %#v", rooms)
	}

	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-a",
		SurfaceSessionID: "feishu:gw-a:chat:oc_empty",
		ChatID:           "oc_empty",
		ActorUserID:      "ou_user1",
		MessageID:        "om_empty_1",
		Text:             "hello team",
	})
	proj, err := tr.Store.GetProjectByChatID(ctx, "oc_empty")
	if err != nil || proj.ID == "" {
		t.Fatalf("expected Team project created cleanly on oc_empty, proj=%#v err=%v", proj, err)
	}
	if got := app.feishuPrimaryGatewayForChat("oc_empty"); got != "gw-a" {
		t.Fatalf("feishuPrimaryGatewayForChat(oc_empty) = %q, want gw-a", got)
	}
}

func TestGroupRouterSoloWorkspaceGroupProtectedAndRollbackable(t *testing.T) {
	gw := &groupRouterTestGateway{}
	app, tr := setupGroupRouterTeamTestApp(t, gw)
	ctx := context.Background()

	app.mu.Lock()
	app.service.MaterializeFeishuRoomState([]state.FeishuRoomStateRecord{{
		RoomID:           "feishu:chat:oc_solo",
		ChatID:           "oc_solo",
		WorkspaceKey:     "/var/workspaces/solo",
		PrimaryGatewayID: "gw-a",
	}})
	_ = app.surfaceResumeRuntime.store.Put(surfaceresume.Entry{
		SurfaceSessionID:   "feishu:gw-a:chat:oc_solo",
		GatewayID:          "gw-a",
		ChatID:             "oc_solo",
		ResumeWorkspaceKey: "/var/workspaces/solo",
	})
	app.materializeSurfaceResumeStateLocked()
	_ = app.syncFeishuRoomStateLocked()
	app.mu.Unlock()

	recBind := doAdminTeamRequest(app, http.MethodPost, "/api/admin/team/roles", `{
		"name": "LeaderA",
		"isLeader": true,
		"backend": "codex",
		"gatewayId": "gw-a",
		"confirmResetSingleChat": true
	}`)
	if recBind.Code != http.StatusOK {
		t.Fatalf("expected 200 bind role, got %d (%s)", recBind.Code, recBind.Body.String())
	}
	var roleResp adminTeamRoleResponse
	_ = json.Unmarshal(recBind.Body.Bytes(), &roleResp)

	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-a",
		SurfaceSessionID: "feishu:gw-a:chat:oc_solo",
		ChatID:           "oc_solo",
		ActorUserID:      "ou_user1",
		MessageID:        "om_solo_1",
		Text:             "start task",
	})
	if _, err := tr.Store.GetProjectByChatID(ctx, "oc_solo"); !errors.Is(err, team.ErrNotFound) {
		t.Fatalf("expected Option A1 block on solo workspace room, got err=%v", err)
	}

	recDel := doAdminTeamRequest(app, http.MethodDelete, "/api/admin/team/roles/"+roleResp.Role.ID, "")
	if recDel.Code != http.StatusOK {
		t.Fatalf("expected 200 delete role, got %d (%s)", recDel.Code, recDel.Body.String())
	}
	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionStatus,
		GatewayID:        "gw-a",
		SurfaceSessionID: "feishu:gw-a:chat:oc_solo",
		ChatID:           "oc_solo",
		ActorUserID:      "ou_user1",
	})
	if app.service.Surface("feishu:gw-a:chat:oc_solo") == nil {
		t.Fatal("expected gw-a to return cleanly to free group room mode after role deletion")
	}
	rooms := app.service.FeishuRoomState()
	if len(rooms) != 1 || rooms[0].WorkspaceKey != "/var/workspaces/solo" {
		t.Fatalf("expected oc_solo WorkspaceKey preserved, got %#v", rooms)
	}
}

func TestGroupRouterDetachedRoomWithResetGenerationAllowsTeamProject(t *testing.T) {
	gw := &groupRouterTestGateway{}
	app, tr := setupGroupRouterTeamTestApp(t, gw)
	ctx := context.Background()

	app.mu.Lock()
	app.service.MaterializeFeishuRoomState([]state.FeishuRoomStateRecord{{
		RoomID:                   "feishu:chat:oc_detached",
		ChatID:                   "oc_detached",
		WorkspaceResetGeneration: 1,
	}})
	_ = app.syncFeishuRoomStateLocked()
	app.mu.Unlock()

	if _, err := tr.Store.UpsertRole(ctx, team.Role{
		ID:        "role-leader",
		Name:      "LeaderA",
		IsLeader:  true,
		Backend:   "codex",
		GatewayID: "gw-a",
	}); err != nil {
		t.Fatal(err)
	}

	_ = app.HandleGatewayAction(ctx, control.Action{
		Kind:             control.ActionTextMessage,
		GatewayID:        "gw-a",
		SurfaceSessionID: "feishu:gw-a:chat:oc_detached",
		ChatID:           "oc_detached",
		ActorUserID:      "ou_user1",
		MessageID:        "om_det_1",
		Text:             "hello team",
	})
	if _, err := tr.Store.GetProjectByChatID(ctx, "oc_detached"); err != nil {
		t.Fatalf("expected detached room with only reset generation to allow Team project creation, got err=%v", err)
	}
}
