package daemon

import (
	"context"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
)

// GroupActionHandler handles inbound Feishu group chat actions outside the
// single-chat daemon lock so group collaboration pipelines stay isolated from p2p.
type GroupActionHandler interface {
	HandleGroupAction(ctx context.Context, action control.Action) *feishu.ActionResult
}

// SetGroupActionHandler installs the group chat action handler.
func (a *App) SetGroupActionHandler(h GroupActionHandler) {
	a.groupHandlerMu.Lock()
	defer a.groupHandlerMu.Unlock()
	a.groupHandler = h
}

func (a *App) groupActionHandler() GroupActionHandler {
	a.groupHandlerMu.RLock()
	defer a.groupHandlerMu.RUnlock()
	return a.groupHandler
}

func isGroupAction(action control.Action) bool {
	if action.Kind == control.ActionFeishuBotAddedToGroup ||
		action.Kind == control.ActionFeishuBotRemovedFromGroup ||
		action.Kind == control.ActionTeamDecision ||
		action.Kind == control.ActionTeamStatusControl {
		return true
	}
	ref, ok := feishuidentity.ParseSurfaceRef(action.SurfaceSessionID)
	return ok && ref.IsChat()
}
