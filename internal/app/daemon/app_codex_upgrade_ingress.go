package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
)

func (a *App) maybeHandleStandaloneCodexUpgradeActionLocked(ctx context.Context, action control.Action) bool {
	tx := a.codexUpgradeRuntime.Active
	if tx == nil || codexUpgradeAllowsAction(action) {
		return false
	}
	a.ensureSurfaceRouteForNotice(action)
	txBackend := normalizeDaemonBackend(tx.Backend)
	if !a.backendUpgradeAffectsSurfaceIDLocked(txBackend, action.SurfaceSessionID) {
		return false
	}

	if strings.TrimSpace(action.SurfaceSessionID) == strings.TrimSpace(tx.InitiatorSurface) {
		a.handleUIEventsLocked(ctx, backendUpgradeBlockedEvents(txBackend, action.SurfaceSessionID, false))
		a.syncSurfaceResumeStateLocked(nil)
		a.syncClaudeWorkspaceProfileStateLocked()
		return true
	}
	hasAttached := strings.TrimSpace(a.service.AttachedInstanceID(action.SurfaceSessionID)) != ""
	if codexUpgradeQueueableInput(action) && hasAttached {
		a.service.PauseSurfaceDispatch(action.SurfaceSessionID)
		events := a.applyIngressActionLocked(action)
		events = append(events, backendUpgradeBlockedEvents(txBackend, action.SurfaceSessionID, true)...)
		a.handleUIEventsLocked(ctx, events)
		a.syncSurfaceResumeStateLocked(nil)
		a.syncClaudeWorkspaceProfileStateLocked()
		return true
	}

	a.handleUIEventsLocked(ctx, backendUpgradeBlockedEvents(txBackend, action.SurfaceSessionID, false))
	a.syncSurfaceResumeStateLocked(nil)
	a.syncClaudeWorkspaceProfileStateLocked()
	return true
}

func codexUpgradeAllowsAction(action control.Action) bool {
	switch action.Kind {
	case control.ActionStatus,
		control.ActionUpgradeCommand,
		control.ActionUpgradeOwnerFlow,
		control.ActionDebugCommand,
		control.ActionReactionCreated,
		control.ActionMessageRecalled:
		return true
	default:
		return false
	}
}

func codexUpgradeQueueableInput(action control.Action) bool {
	switch action.Kind {
	case control.ActionTextMessage,
		control.ActionImageMessage,
		control.ActionFileMessage:
		return true
	default:
		return false
	}
}

func backendUpgradeBlockedEvents(backend agentproto.Backend, surfaceID string, queued bool) []eventcontract.Event {
	displayName := backendupgrade.DisplayName(normalizeDaemonBackend(backend))
	text := fmt.Sprintf("当前正在升级 %s。请等待完成后再继续操作。", displayName)
	if queued {
		text = fmt.Sprintf("当前正在升级 %s，这条输入会在升级完成后执行。", displayName)
	}
	return []eventcontract.Event{{
		Kind:             eventcontract.KindNotice,
		SurfaceSessionID: strings.TrimSpace(surfaceID),
		Notice: &control.Notice{
			Code: "codex_upgrade_running",
			Text: text,
		},
	}}
}
