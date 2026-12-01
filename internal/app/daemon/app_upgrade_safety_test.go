package daemon

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	codexupgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/codexupgraderuntime"
	upgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/upgraderuntime"
	"github.com/kxn/codex-remote-feishu/internal/app/install"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func TestSelfUpgradeAndBackendUpgradeAreMutuallyExclusive(t *testing.T) {
	gateway := newLifecycleGateway()
	app, statePath := newUpgradeTestApp(t, gateway)
	app.service.MaterializeSurface("surface-1", "main", "chat-1", "user-1")

	app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
		return backendupgrade.Inspection{
			Backend:        opts.Backend,
			DisplayName:    backendupgrade.DisplayName(opts.Backend),
			ResolvedBinary: "/tmp/bin/claude",
			RealBinary:     "/tmp/bin/claude",
			CurrentVersion: "1.0.0",
			LatestVersion:  "1.1.0",
			TargetVersion:  "1.1.0",
			Strategy:       backendupgrade.StrategyCLISelfUpdate,
			Upgradeable:    true,
			HasUpdate:      true,
		}
	}

	// Case 1: active backend upgrade blocks self-upgrade entrypoints.
	app.mu.Lock()
	app.codexUpgradeRuntime.Active = &codexupgraderuntime.Transaction{ID: "tx-1", Backend: agentproto.BackendClaude}
	latestEvents := app.handleUpgradeLatestCommand(control.DaemonCommand{SurfaceSessionID: "surface-1"}, install.InstallState{StatePath: statePath})
	trackEvents := app.setTrackEvents("surface-1", install.InstallState{StatePath: statePath, CurrentTrack: install.ReleaseTrackBeta}, install.ReleaseTrackProduction)
	localEvents := app.handleUpgradeLocalCommand(control.DaemonCommand{SurfaceSessionID: "surface-1"}, install.InstallState{StatePath: statePath})
	app.codexUpgradeRuntime.Active = nil
	app.mu.Unlock()

	for _, ev := range append(append(latestEvents, trackEvents...), localEvents...) {
		if ev.Notice == nil || ev.Notice.Code != "upgrade_blocked_by_backend_upgrade" {
			t.Fatalf("expected upgrade_blocked_by_backend_upgrade notice, got %#v", ev)
		}
	}

	// Case 2: active self-upgrade blocks backend upgrade command, preflight, and HTTP admin start.
	app.mu.Lock()
	app.upgradeRuntime.StartInFlight = true
	app.upgradeRuntime.StartStartedAt = time.Now().UTC()
	backendEvents := app.openBackendUpgradeOwnerFlowLocked(control.DaemonCommand{SurfaceSessionID: "surface-1"}, agentproto.BackendClaude)
	app.mu.Unlock()

	if len(backendEvents) != 1 || backendEvents[0].Notice == nil || backendEvents[0].Notice.Code != "codex_upgrade_blocked_by_self_upgrade" {
		t.Fatalf("expected codex_upgrade_blocked_by_self_upgrade notice, got %#v", backendEvents)
	}
	preflight, err := app.preflightBackendUpgrade(context.Background(), agentproto.BackendClaude, "surface-1", true)
	if err != nil {
		t.Fatalf("preflightBackendUpgrade: %v", err)
	}
	if preflight.CanUpgrade {
		t.Fatalf("expected CanUpgrade=false while StartInFlight, got %#v", preflight)
	}
	startRec := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/claude/upgrade/start", `{}`)
	if startRec.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 Conflict during StartInFlight, got %d body=%s", startRec.Code, startRec.Body.String())
	}

	// Case 3: on-disk PendingUpgrade{Phase: switching} blocks startBackendUpgrade too.
	app.mu.Lock()
	app.upgradeRuntime.StartInFlight = false
	app.upgradeRuntime.StartStartedAt = time.Time{}
	app.mu.Unlock()
	if err := install.WriteState(statePath, install.InstallState{
		StatePath:         statePath,
		CurrentBinaryPath: filepath.Join(filepath.Dir(statePath), "codex-remote"),
		VersionsRoot:      filepath.Join(filepath.Dir(statePath), "releases"),
		PendingUpgrade:    &install.PendingUpgrade{Phase: install.PendingUpgradePhaseSwitching, TargetVersion: "v1.1.0"},
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	startRec2 := performAdminRequest(t, app, http.MethodPost, "/api/admin/backends/claude/upgrade/start", `{}`)
	if startRec2.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 Conflict while PendingUpgrade=switching on disk, got %d body=%s", startRec2.Code, startRec2.Body.String())
	}
}

func TestAppShutdownCancelsAndDrainsActiveBackendUpgrade(t *testing.T) {
	app := newBackendUpgradeTestApp(t)
	started := make(chan struct{})
	cleaned := make(chan struct{})
	app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
		return backendupgrade.Inspection{
			Backend:        opts.Backend,
			DisplayName:    backendupgrade.DisplayName(opts.Backend),
			ResolvedBinary: "/tmp/bin/claude",
			CurrentVersion: "1.0.0",
			LatestVersion:  "1.2.0",
			TargetVersion:  "1.2.0",
			Strategy:       backendupgrade.StrategyCLISelfUpdate,
			Upgradeable:    true,
			HasUpdate:      true,
		}
	}
	app.codexUpgradeRuntime.RunBackendUpgrade = func(ctx context.Context, _ backendupgrade.Inspection, _ string, _ []string, _ string) (backendupgrade.RunResult, error) {
		close(started)
		<-ctx.Done()
		time.Sleep(40 * time.Millisecond)
		close(cleaned)
		return backendupgrade.RunResult{}, ctx.Err()
	}

	if _, err := app.startBackendUpgrade(context.Background(), backendUpgradeStartRequest{Backend: agentproto.BackendClaude}); err != nil {
		t.Fatalf("startBackendUpgrade: %v", err)
	}
	<-started

	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case <-cleaned:
	default:
		t.Fatal("expected App.Shutdown to wait for active backend CLI upgrade cleanup before returning")
	}
}

func TestUpgradeStartInFlightGuardsAndStaleSelfHeal(t *testing.T) {
	gateway := newLifecycleGateway()
	app, statePath := newUpgradeTestApp(t, gateway)
	app.service.MaterializeSurface("surface-1", "main", "chat-1", "user-1")

	app.mu.Lock()
	flow := app.newUpgradeOwnerFlowLocked("surface-1", "user-1", "om-1", upgraderuntime.OwnerFlowStageConfirm)
	app.upgradeRuntime.StartInFlight = true
	app.upgradeRuntime.StartStartedAt = time.Now().UTC()

	trackEvents := app.setTrackEvents("surface-1", install.InstallState{StatePath: statePath, CurrentTrack: install.ReleaseTrackBeta}, install.ReleaseTrackProduction)
	checkEvents := app.startUpgradeOwnerCheckLocked(control.DaemonCommand{SurfaceSessionID: "surface-1", PickerID: flow.FlowID})
	confirmEvents := app.confirmUpgradeOwnerFlowLocked(control.DaemonCommand{SurfaceSessionID: "surface-1", PickerID: flow.FlowID})
	app.mu.Unlock()

	for _, ev := range append(append(trackEvents, checkEvents...), confirmEvents...) {
		if ev.Notice == nil || (ev.Notice.Code != "upgrade_track_busy" && ev.Notice.Code != "upgrade_busy") {
			t.Fatalf("expected busy guard notice during StartInFlight, got %#v", ev)
		}
	}

	// Simulate crashed helper leaving StartInFlight stuck for > 90s with StartCancel == nil.
	app.mu.Lock()
	app.upgradeRuntime.StartStartedAt = time.Now().UTC().Add(-2 * time.Minute)
	app.upgradeRuntime.StartCancel = nil
	healed := app.clearStaleUpgradeStartInFlightLocked(time.Now().UTC())
	stillInFlight := app.upgradeRuntime.StartInFlight
	app.mu.Unlock()
	if !healed || stillInFlight {
		t.Fatalf("expected stale StartInFlight to self-heal, healed=%v stillInFlight=%v", healed, stillInFlight)
	}
}

func TestPendingUpgradeStartAbortedDetectsPostDownloadCancel(t *testing.T) {
	gateway := newLifecycleGateway()
	app, _ := newUpgradeTestApp(t, gateway)
	app.service.MaterializeSurface("surface-1", "main", "chat-1", "user-1")

	ctx, cancel := context.WithCancel(context.Background())
	app.mu.Lock()
	flow := app.newUpgradeOwnerFlowLocked("surface-1", "user-1", "om-1", upgraderuntime.OwnerFlowStageRunning)
	app.upgradeRuntime.StartInFlight = true
	abortedInitially := app.pendingUpgradeStartAbortedLocked(ctx, upgradeStartRequest{FlowID: flow.FlowID})
	cancel()
	abortedAfterCtx := app.pendingUpgradeStartAbortedLocked(ctx, upgradeStartRequest{FlowID: flow.FlowID})
	ctx2 := context.Background()
	flow.CancelRequested = true
	abortedAfterFlag := app.pendingUpgradeStartAbortedLocked(ctx2, upgradeStartRequest{FlowID: flow.FlowID})
	app.mu.Unlock()

	if abortedInitially {
		t.Fatal("expected active uncancelled flow not to be aborted")
	}
	if !abortedAfterCtx || !abortedAfterFlag {
		t.Fatalf("expected abort after ctx cancel (%v) and flow CancelRequested (%v)", abortedAfterCtx, abortedAfterFlag)
	}
}

func TestUpgradeOwnerConfirmEventShowsDowngradeWarning(t *testing.T) {
	flow := &upgraderuntime.OwnerCardFlowRecord{
		FlowID:         "upgrade-owner-1",
		Track:          install.ReleaseTrackProduction,
		CurrentVersion: "v1.11.0-beta.1",
		TargetVersion:  "v1.10.0",
	}
	ev := upgradeOwnerConfirmEvent("surface-1", flow, install.InstallState{
		CurrentTrack:   install.ReleaseTrackProduction,
		CurrentVersion: "v1.11.0-beta.1",
	})
	view := catalogFromUIEvent(t, ev)
	if view == nil || view.Title != "确认版本降级" {
		t.Fatalf("expected downgrade card title, got %#v", view)
	}
	var noticeText []string
	for _, sec := range view.NoticeSections {
		noticeText = append(noticeText, sec.Lines...)
	}
	if !strings.Contains(strings.Join(noticeText, "\n"), "降级") {
		t.Fatalf("expected downgrade warning in card notice sections, got %#v", view.NoticeSections)
	}
}

func TestRefreshUpgradeVisibilityCacheSingleFlight(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	gateway := newLifecycleGateway()
	app, _ := newUpgradeTestApp(t, gateway)

	// Calling cachedUpgradeVisibleLocked across all 5 backends on cold cache must start at most 1 refresh.
	app.mu.Lock()
	var triggered int
	for _, b := range []agentproto.Backend{agentproto.BackendCodex, agentproto.BackendClaude, agentproto.BackendOpenCode, agentproto.BackendAntigravity, agentproto.BackendDeepSeek} {
		if app.cachedUpgradeVisibleLocked(b) {
			t.Fatalf("expected %s to be hidden with empty PATH", b)
		}
		if app.codexUpgradeRuntime.VisibilityCacheRefreshing {
			triggered++
		}
	}
	app.mu.Unlock()
	if triggered == 0 {
		t.Fatal("expected cold cache lookup to mark VisibilityCacheRefreshing=true")
	}

	// Wait for the background refresh goroutine triggered above to finish.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		app.mu.Lock()
		refreshing := app.codexUpgradeRuntime.VisibilityCacheRefreshing
		cacheLen := len(app.codexUpgradeRuntime.VisibilityCache)
		app.mu.Unlock()
		if !refreshing && cacheLen == 5 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Also verify refreshUpgradeVisibilityCache resets VisibilityCacheRefreshing under mock InspectBackend.
	var inspectCount int32
	firstEntered := make(chan struct{})
	release := make(chan struct{})
	app.mu.Lock()
	app.codexUpgradeRuntime.VisibilityCacheRefreshing = true
	app.codexUpgradeRuntime.InspectBackend = func(_ context.Context, opts backendupgrade.InspectOptions) backendupgrade.Inspection {
		if atomic.AddInt32(&inspectCount, 1) == 1 {
			close(firstEntered)
		}
		<-release
		return backendupgrade.Inspection{Backend: opts.Backend, Upgradeable: true}
	}
	app.mu.Unlock()

	go app.refreshUpgradeVisibilityCache()
	<-firstEntered
	close(release)

	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		app.mu.Lock()
		refreshing := app.codexUpgradeRuntime.VisibilityCacheRefreshing
		cacheLen := len(app.codexUpgradeRuntime.VisibilityCache)
		app.mu.Unlock()
		if !refreshing && cacheLen == 5 {
			if got := atomic.LoadInt32(&inspectCount); got != 5 {
				t.Fatalf("expected 5 backend inspections, got %d", got)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for visibility cache refresh to finish")
}

func TestHandleUpgradeLocalCommandRunsAsynchronouslyWithoutHoldingMutex(t *testing.T) {
	gateway := newLifecycleGateway()
	app, statePath := newUpgradeTestApp(t, gateway)
	app.service.MaterializeSurface("surface-1", "main", "chat-1", "user-1")

	stateValue, err := install.LoadState(statePath)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	artifactPath := install.LocalUpgradeArtifactPath(stateValue)
	if err := os.MkdirAll(filepath.Dir(artifactPath), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(artifactPath, []byte("local-binary"), 0o755); err != nil {
		t.Fatalf("WriteFile artifact: %v", err)
	}
	_ = runtime.GOOS

	app.mu.Lock()
	events := app.handleUpgradeLocalCommand(control.DaemonCommand{
		GatewayID:        "main",
		SurfaceSessionID: "surface-1",
		SourceMessageID:  "msg-local-1",
		Text:             "/upgrade local",
	}, stateValue)
	inFlight := app.upgradeRuntime.StartInFlight
	app.mu.Unlock()

	if !inFlight {
		t.Fatal("expected /upgrade local to mark StartInFlight immediately")
	}
	if len(events) != 1 || events[0].Notice == nil || events[0].Notice.Code != "upgrade_local_prepare_started" {
		t.Fatalf("expected immediate upgrade_local_prepare_started notice, got %#v", events)
	}

	// Wait for the background goroutine to finish failing on dummy binary before TempDir cleanup.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		app.mu.Lock()
		stillInFlight := app.upgradeRuntime.StartInFlight
		app.mu.Unlock()
		if !stillInFlight {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Ensure helper exe name reference doesn't fail compile check on unused imports.
	_ = feishu.OperationSendCard
	_ = xutil.ExecutableName(runtime.GOOS)
}
