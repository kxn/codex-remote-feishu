package acp

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	rpcKindSessionNewCatalogProbe = "session/new_catalog_probe"
	rpcKindSessionClose           = "session/close"
)

func (t *Translator) canProbeModelCatalog() bool {
	if t == nil || !t.cachesModelCatalog() {
		return false
	}
	if !t.serverCaps.Initialized {
		return true
	}
	return t.serverCaps.Close
}

func (t *Translator) hasPendingCatalogProbe() bool {
	if t == nil {
		return false
	}
	for _, pending := range t.pendingRPC {
		if pending.Kind == rpcKindSessionNewCatalogProbe {
			return true
		}
	}
	return false
}

func (t *Translator) catalogProbeCWD() string {
	if t != nil {
		if cwd := strings.TrimSpace(t.probeCWD); cwd != "" {
			return cwd
		}
	}
	if tmp := pathcanon.Native(os.TempDir()); strings.TrimSpace(tmp) != "" {
		return tmp
	}
	if t != nil {
		return strings.TrimSpace(t.workspaceRoot)
	}
	return ""
}

func (t *Translator) startCatalogProbe(command agentproto.Command) (Result, error) {
	requestID := t.NextRequest("session-catalog-probe")
	t.pendingRPC[requestID] = pendingRPC{
		Kind:      rpcKindSessionNewCatalogProbe,
		RequestID: requestID,
		Command:   command,
	}
	frame, err := marshalLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      requestID,
		"method":  "session/new",
		"params": map[string]any{
			"cwd":        t.catalogProbeCWD(),
			"mcpServers": []any{},
		},
	})
	if err != nil {
		delete(t.pendingRPC, requestID)
		return Result{}, err
	}
	return Result{OutboundToChild: [][]byte{frame}}, nil
}

func (t *Translator) observeCatalogProbeResponse(pending pendingRPC, payload map[string]any, result Result) (Result, error) {
	session := t.parseSessionStateFromPayload(sessionState{}, payload)
	if sessionID := strings.TrimSpace(xutil.LookupStringFromAny(payload["sessionId"])); sessionID != "" {
		closeReqID := t.NextRequest("session-close")
		t.pendingRPC[closeReqID] = pendingRPC{
			Kind:      rpcKindSessionClose,
			RequestID: closeReqID,
			SessionID: sessionID,
			Command:   pending.Command,
		}
		frame, err := marshalLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      closeReqID,
			"method":  "session/close",
			"params": map[string]any{
				"sessionId": sessionID,
			},
		})
		if err != nil {
			delete(t.pendingRPC, closeReqID)
		} else {
			result.OutboundToChild = append(result.OutboundToChild, frame)
		}
	}

	if event, ok := modelCatalogEventForConfigOptions(t.dialect, session, pending.Command.CommandID); ok && event.ModelCatalog != nil {
		t.cacheModelCatalogEvent(event)
		event.ModelCatalog.IncludeHidden = pending.Command.ModelList.IncludeHidden
		result.Events = append(result.Events, event)
		return result, nil
	}

	result.Events = append(result.Events, agentproto.Event{
		Kind:      agentproto.EventModelCatalogUpdated,
		CommandID: pending.Command.CommandID,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			IncludeHidden: pending.Command.ModelList.IncludeHidden,
			Unsupported:   false,
			ErrorMessage:  fmt.Sprintf("%s 未返回可用模型配置。", t.dialectLabel()),
			RefreshedAt:   time.Now().UTC(),
		},
	})
	return result, nil
}

func (t *Translator) observeCatalogProbeError(pending pendingRPC, errorPayload any, result Result) Result {
	problem := normalizeACPRPCError(t.dialect, errorPayload, agentproto.ErrorInfo{
		Layer:            "wrapper",
		Stage:            "observe_server",
		Operation:        "session/new",
		CommandID:        pending.Command.CommandID,
		SurfaceSessionID: pending.Command.Origin.Surface,
	})
	errMsg := strings.TrimSpace(problem.Message)
	if errMsg == "" {
		errMsg = fmt.Sprintf("%s 探测可用模型列表失败。", t.dialectLabel())
	}
	t.Debugf("%s catalog probe failed (degrading without system error): command=%s err=%s",
		t.dialectPrefix(), pending.Command.CommandID, errMsg)
	result.Events = append(result.Events, agentproto.Event{
		Kind:      agentproto.EventModelCatalogUpdated,
		CommandID: pending.Command.CommandID,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			IncludeHidden: pending.Command.ModelList.IncludeHidden,
			Unsupported:   false,
			ErrorMessage:  errMsg,
			RefreshedAt:   time.Now().UTC(),
		},
	})
	return result
}

func (t *Translator) anySessionWithModelCatalog(commandID string) (agentproto.Event, bool) {
	if t == nil || len(t.sessions) == 0 {
		return agentproto.Event{}, false
	}
	ids := make([]string, 0, len(t.sessions))
	for id := range t.sessions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if event, ok := modelCatalogEventForConfigOptions(t.dialect, t.sessions[id], commandID); ok && event.ModelCatalog != nil {
			return event, true
		}
	}
	return agentproto.Event{}, false
}

func (t *Translator) sessionCatalogAndSettingsEvents(sessionID string, session sessionState, commandID string, includeMode bool, includeCatalogOnThoughtOnly bool) []agentproto.Event {
	var events []agentproto.Event
	if settingsEvent, ok := threadSettingsEventForCurrentModel(sessionID, session); ok {
		events = append(events, settingsEvent)
	}
	if includeMode {
		if modeEvent, ok := threadSettingsEventForCurrentMode(sessionID, session); ok {
			events = append(events, modeEvent)
		}
	}
	if (t.cachesModelCatalog() && len(session.ModelOptions) > 0) ||
		includeCatalogOnThoughtOnly ||
		len(acpReasoningEffortCatalogOptions(t.dialect, session.EffortOptions)) > 0 {
		if catalogEvent, ok := modelCatalogEventForConfigOptions(t.dialect, session, commandID); ok {
			t.cacheModelCatalogEvent(catalogEvent)
			events = append(events, catalogEvent)
		}
	}
	return events
}
