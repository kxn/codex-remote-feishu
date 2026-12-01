package daemon

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/kxn/codex-remote-feishu/internal/adapter/relayws"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

// TeamCarrierHandler routes team-owned wrapper carriers away from p2p
// single-chat ingress and orchestrator.Service state.
type TeamCarrierHandler interface {
	OwnsInstance(instanceID string) bool
	OnCarrierHello(ctx context.Context, meta relayws.ConnectionMeta, hello agentproto.Hello)
	OnCarrierEvents(ctx context.Context, meta relayws.ConnectionMeta, instanceID string, events []agentproto.Event)
	OnCarrierCommandAck(ctx context.Context, meta relayws.ConnectionMeta, instanceID string, ack agentproto.CommandAck)
	OnCarrierDisconnect(ctx context.Context, meta relayws.ConnectionMeta, instanceID string)
}

func (a *App) SetTeamCarrierHandler(h TeamCarrierHandler) {
	a.teamCarrierMu.Lock()
	defer a.teamCarrierMu.Unlock()
	a.teamCarrier = h
}

func (a *App) teamCarrierHandler() TeamCarrierHandler {
	a.teamCarrierMu.RLock()
	defer a.teamCarrierMu.RUnlock()
	return a.teamCarrier
}

func (a *App) SetTeamToolHandler(h http.Handler) {
	a.teamToolMu.Lock()
	defer a.teamToolMu.Unlock()
	a.teamTool = h
}

func (a *App) teamToolHandler() http.Handler {
	a.teamToolMu.RLock()
	defer a.teamToolMu.RUnlock()
	return a.teamTool
}

func (a *App) SendCarrierCommand(instanceID string, cmd agentproto.Command) error {
	return a.relay.SendCommand(instanceID, cmd)
}

func (a *App) CloseCarrierConnection(instanceID string, connID uint64) bool {
	return a.relay.CloseConnection(instanceID, connID)
}

func (a *App) hasCarrierConnection(instanceID string, connID uint64) bool {
	if a == nil || a.relay == nil {
		return false
	}
	return a.relay.HasConnection(instanceID, connID)
}

func (a *App) serveTeamToolHTTP(w http.ResponseWriter, r *http.Request) {
	h := a.teamToolHandler()
	if h == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      false,
			"error":   "unavailable",
			"message": "team tool handler not configured",
		})
		return
	}
	h.ServeHTTP(w, r)
}
