package acp

import (
	"fmt"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (t *Translator) translatePromptSend(command agentproto.Command) (Result, error) {
	mode := command.Target.EffectivePromptExecutionMode()
	threadID := strings.TrimSpace(command.Target.ThreadID)
	if mode == agentproto.PromptExecutionModeForkEphemeral {
		return t.translatePromptFork(command)
	}
	if mode == agentproto.PromptExecutionModeStartNew || mode == agentproto.PromptExecutionModeStartEphemeral || threadID == "" {
		requestID := t.NextRequest("session-new")
		t.pendingRPC[requestID] = pendingRPC{Kind: "session/new", RequestID: requestID, Command: command}
		params := map[string]any{
			"cwd":        t.commandCWD(command),
			"mcpServers": t.mcpServersParam(),
		}
		t.applySessionMetaParams(params, command.Target.Purpose)
		frame, err := marshalLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      requestID,
			"method":  "session/new",
			"params":  params,
		})
		if err != nil {
			return Result{}, err
		}
		return Result{OutboundToChild: [][]byte{frame}}, nil
	}
	if t.currentSessionID != threadID {
		if t.isDeepSeek() && t.openSessions[threadID] {
			t.currentSessionID = threadID
			session := t.sessions[threadID]
			focusEvent := agentproto.Event{
				CommandID:   command.CommandID,
				Kind:        agentproto.EventThreadFocused,
				ThreadID:    threadID,
				CWD:         t.canonicalCWD(session.CWD, command.Target.CWD, t.workspaceRoot),
				FocusSource: t.dialectFocusSource(),
				Initiator:   commandInitiator(command),
			}
			promptResult, err := t.startPromptForSession(threadID, command)
			if err != nil {
				return Result{}, err
			}
			promptResult.Events = append([]agentproto.Event{focusEvent}, promptResult.Events...)
			return promptResult, nil
		}
		requestID := t.NextRequest("session-resume")
		t.pendingRPC[requestID] = pendingRPC{Kind: "session/resume", RequestID: requestID, Command: command}
		params := map[string]any{
			"cwd":        t.commandCWD(command),
			"sessionId":  threadID,
			"mcpServers": t.mcpServersParam(),
		}
		t.applySessionMetaParams(params, command.Target.Purpose)
		frame, err := marshalLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      requestID,
			"method":  "session/resume",
			"params":  params,
		})
		if err != nil {
			return Result{}, err
		}
		return Result{OutboundToChild: [][]byte{frame}}, nil
	}
	return t.startPromptForSession(threadID, command)
}

func opencodeACPModeForPlanOverride(value string) (string, bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return "", false, nil
	case "on", "plan":
		return "plan", true, nil
	case "off", "build":
		return "build", true, nil
	default:
		return "", false, fmt.Errorf("unsupported OpenCode plan mode override %q", value)
	}
}

func opencodeACPEffortForReasoningOverride(value string) (string, bool, error) {
	if strings.TrimSpace(value) == "" {
		return "", false, nil
	}
	effort := normalizeOpenCodeReasoningEffort(value)
	if effort == "" {
		return "", false, fmt.Errorf("unsupported OpenCode reasoning effort override %q", value)
	}
	return effort, true, nil
}

func (t *Translator) translatePromptFork(command agentproto.Command) (Result, error) {
	if t.isAntigravity() || t.isDeepSeek() || (t.serverCaps.Initialized && !t.serverCaps.Fork) {
		return Result{}, agentproto.ErrorInfo{
			Code:             t.dialectErrorCode("fork_not_supported"),
			Layer:            "wrapper",
			Stage:            "translate_command",
			Operation:        string(command.Kind),
			Message:          fmt.Sprintf("%s ACP 当前不支持会话分支（session/fork）。", t.dialectLabel()),
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		}.Normalize()
	}
	sourceThreadID := xutil.FirstNonEmpty(command.Target.SourceThreadID, command.Target.ThreadID)
	if sourceThreadID == "" {
		return Result{}, fmt.Errorf("prompt.send fork_ephemeral requires source thread id")
	}
	requestID := t.NextRequest("session-fork")
	t.pendingRPC[requestID] = pendingRPC{Kind: "session/fork", Command: command}
	frame, err := marshalLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      requestID,
		"method":  "session/fork",
		"params": map[string]any{
			"cwd":        t.commandCWD(command),
			"sessionId":  sourceThreadID,
			"mcpServers": t.mcpServersParam(),
		},
	})
	if err != nil {
		return Result{}, err
	}
	return Result{OutboundToChild: [][]byte{frame}}, nil
}

func (t *Translator) translateTurnInterrupt(command agentproto.Command) (Result, error) {
	sessionID := xutil.FirstNonEmpty(command.Target.ThreadID, t.currentSessionID)
	for reqID, pending := range t.pendingRPC {
		if pending.Cancelled {
			continue
		}
		if pending.Kind != "session/new" && pending.Kind != "session/resume" && pending.Kind != "session/set_config_option" {
			continue
		}
		matches := (sessionID != "" && (pending.SessionID == sessionID || pending.Command.Target.ThreadID == sessionID)) ||
			(sessionID == "" && pending.Kind == "session/new" && (command.Target.ThreadID == "" || pending.Command.Target.ThreadID == command.Target.ThreadID))
		if matches {
			pending.Cancelled = true
			t.pendingRPC[reqID] = pending
		}
	}
	if sessionID == "" {
		return Result{}, nil
	}
	if turn := t.activeTurns[sessionID]; turn != nil {
		turn.Completed = true
	}
	outbound := t.cancelPendingPermissionsForSession(sessionID)
	frame, err := marshalLine(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/cancel",
		"params": map[string]any{
			"sessionId": sessionID,
		},
	})
	if err != nil {
		return Result{}, err
	}
	outbound = append(outbound, frame)
	return Result{OutboundToChild: outbound}, nil
}

func (t *Translator) translateRequestRespond(command agentproto.Command) (Result, error) {
	requestID := strings.TrimSpace(command.Request.RequestID)
	if requestID == "" {
		return Result{}, nil
	}
	pending, ok := t.pendingPermissions[requestID]
	if !ok {
		return Result{}, agentproto.ErrorInfo{
			Code:             t.dialectErrorCode("request_not_found"),
			Layer:            "wrapper",
			Stage:            "translate_command",
			Operation:        string(command.Kind),
			Message:          fmt.Sprintf("%s runtime 找不到要响应的 request。", t.dialectLabel()),
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
			RequestID:        requestID,
		}
	}
	delete(t.pendingPermissions, requestID)
	optionID := resolvePermissionOptionIDWithOptions(command.Request.Response, pending.Options)
	if optionID == "" {
		optionID = deepseekPermissionFallbackOptionID(pending.Options, false)
	}
	if isPermissionCancelResponse(command.Request.Response) || optionID == "" {
		frame, err := marshalLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      pending.NativeID,
			"result": map[string]any{
				"outcome": map[string]any{
					"outcome": "cancelled",
				},
			},
		})
		if err != nil {
			return Result{}, err
		}
		return Result{
			Events: []agentproto.Event{{
				Kind:      agentproto.EventRequestResolved,
				CommandID: command.CommandID,
				ThreadID:  pending.ThreadID,
				TurnID:    pending.TurnID,
				RequestID: requestID,
				Status:    "resolved",
			}},
			OutboundToChild: [][]byte{frame},
		}, nil
	}
	switch permissionApprovalGrant(optionID, pending.Options) {
	case "once":
		t.writeApprovals[pending.ThreadID] = writeApproval{Remaining: 1}
	case "always":
		t.writeApprovals[pending.ThreadID] = writeApproval{Always: true}
	}
	frame, err := marshalLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      pending.NativeID,
		"result": map[string]any{
			"outcome": map[string]any{
				"outcome":  "selected",
				"optionId": optionID,
			},
		},
	})
	if err != nil {
		return Result{}, err
	}
	return Result{
		Events: []agentproto.Event{{
			Kind:      agentproto.EventRequestResolved,
			CommandID: command.CommandID,
			ThreadID:  pending.ThreadID,
			TurnID:    pending.TurnID,
			RequestID: requestID,
			Status:    "resolved",
		}},
		OutboundToChild: [][]byte{frame},
	}, nil
}

func (t *Translator) translateThreadsRefresh(command agentproto.Command) (Result, error) {
	requestID := t.NextRequest("session-list")
	t.pendingRPC[requestID] = pendingRPC{Kind: "session/list", Command: command}
	frame, err := marshalLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      requestID,
		"method":  "session/list",
		"params": map[string]any{
			"cwd": t.commandCWD(command),
		},
	})
	if err != nil {
		return Result{}, err
	}
	return Result{OutboundToChild: [][]byte{frame}}, nil
}

func (t *Translator) translateThreadHistoryRead(command agentproto.Command) (Result, error) {
	sessionID := strings.TrimSpace(command.Target.ThreadID)
	if sessionID == "" {
		return Result{}, fmt.Errorf("thread.history.read requires thread id")
	}
	if t.isDeepSeek() || (t.serverCaps.Initialized && !t.serverCaps.LoadSession) {
		return t.translateUnsupportedThreadHistoryRead(command), nil
	}
	t.historyHydrations[sessionID] = newHistoryHydration(t.dialectPrefix(), command, t.commandCWD(command))
	requestID := t.NextRequest("session-load")
	t.pendingRPC[requestID] = pendingRPC{Kind: "session/load", Command: command}
	frame, err := marshalLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      requestID,
		"method":  "session/load",
		"params": map[string]any{
			"cwd":        t.commandCWD(command),
			"sessionId":  sessionID,
			"mcpServers": t.mcpServersParam(),
		},
	})
	if err != nil {
		return Result{}, err
	}
	return Result{OutboundToChild: [][]byte{frame}}, nil
}

func (t *Translator) translateModelList(command agentproto.Command) (Result, error) {
	session := t.sessions[t.currentSessionID]
	event, ok := modelCatalogEventForConfigOptions(t.dialect, session, command.CommandID)
	if !ok || event.ModelCatalog == nil {
		event, ok = t.anySessionWithModelCatalog(command.CommandID)
	}
	if ok && event.ModelCatalog != nil {
		t.cacheModelCatalogEvent(event)
		event.ModelCatalog.IncludeHidden = command.ModelList.IncludeHidden
		return Result{Events: []agentproto.Event{event}}, nil
	}
	if t.cachesModelCatalog() {
		if t.lastModelCatalog != nil {
			cached := agentproto.CloneModelCatalogSnapshot(t.lastModelCatalog)
			cached.IncludeHidden = command.ModelList.IncludeHidden
			cached.RefreshedAt = time.Now().UTC()
			return Result{Events: []agentproto.Event{{
				Kind:         agentproto.EventModelCatalogUpdated,
				CommandID:    command.CommandID,
				ModelCatalog: cached,
			}}}, nil
		}
		if t.canProbeModelCatalog() {
			if t.hasPendingCatalogProbe() {
				return Result{}, nil
			}
			return t.startCatalogProbe(command)
		}
		return Result{Events: []agentproto.Event{{
			Kind:      agentproto.EventModelCatalogUpdated,
			CommandID: command.CommandID,
			ModelCatalog: &agentproto.ModelCatalogSnapshot{
				IncludeHidden: command.ModelList.IncludeHidden,
				Unsupported:   true,
				ErrorMessage:  fmt.Sprintf("%s 尚未建立会话，发送首条消息或恢复会话后会自动加载模型列表。", t.dialectLabel()),
				RefreshedAt:   time.Now().UTC(),
			},
		}}}, nil
	}
	event = agentproto.Event{
		Kind:      agentproto.EventModelCatalogUpdated,
		CommandID: command.CommandID,
		ModelCatalog: &agentproto.ModelCatalogSnapshot{
			IncludeHidden: command.ModelList.IncludeHidden,
			Unsupported:   true,
			ErrorMessage:  fmt.Sprintf("%s 尚未返回可用模型配置。", t.dialectLabel()),
			RefreshedAt:   time.Now().UTC(),
		},
	}
	return Result{Events: []agentproto.Event{event}}, nil
}

func modelCatalogEventForConfigOptions(dialect Dialect, session sessionState, commandID string) (agentproto.Event, bool) {
	snapshot := agentproto.ModelCatalogSnapshot{
		RefreshedAt: time.Now().UTC(),
	}
	fallbackEfforts := acpReasoningEffortCatalogOptions(dialect, session.EffortOptions)
	hasPerModelEffortMap := len(session.ModelSupportedEfforts) > 0
	for _, option := range session.ModelOptions {
		if strings.TrimSpace(option.Value) == "" {
			continue
		}
		isCurrentModel := strings.EqualFold(option.Value, session.CurrentModel)
		var reasoningEfforts []agentproto.ReasoningEffortOption
		if hasPerModelEffortMap {
			if perModel := session.ModelSupportedEfforts[option.Value]; len(perModel) > 0 {
				reasoningEfforts = acpReasoningEffortCatalogOptions(dialect, perModel)
			}
		} else if normalizeDialect(dialect) != DialectDeepSeek || isCurrentModel {
			reasoningEfforts = fallbackEfforts
		}
		defaultEffort := ""
		if isCurrentModel {
			defaultEffort = session.CurrentEffort
		} else if !hasPerModelEffortMap && normalizeDialect(dialect) != DialectDeepSeek {
			defaultEffort = session.CurrentEffort
		} else if len(reasoningEfforts) > 0 {
			defaultEffort = defaultEffortForOptions(reasoningEfforts)
		}
		snapshot.Entries = append(snapshot.Entries, agentproto.ModelCatalogEntry{
			ID:                        option.Value,
			Model:                     option.Value,
			DisplayName:               xutil.FirstNonEmpty(option.Name, option.Value),
			SupportedReasoningEfforts: reasoningEfforts,
			DefaultReasoningEffort:    defaultEffort,
			IsDefault:                 isCurrentModel,
		})
	}
	if len(snapshot.Entries) == 0 {
		return agentproto.Event{}, false
	}
	return agentproto.Event{
		Kind:         agentproto.EventModelCatalogUpdated,
		CommandID:    commandID,
		ModelCatalog: &snapshot,
	}, true
}

func defaultEffortForOptions(options []agentproto.ReasoningEffortOption) string {
	for _, opt := range options {
		if opt.ReasoningEffort == "medium" {
			return "medium"
		}
	}
	for _, opt := range options {
		if opt.ReasoningEffort == "high" {
			return "high"
		}
	}
	if len(options) > 0 {
		return options[0].ReasoningEffort
	}
	return ""
}

func acpReasoningEffortCatalogOptions(dialect Dialect, options []reasoningEffortOption) []agentproto.ReasoningEffortOption {
	if len(options) == 0 {
		return nil
	}
	out := make([]agentproto.ReasoningEffortOption, 0, len(options))
	for _, option := range options {
		effort := normalizeACPReasoningEffort(dialect, option.Value)
		if effort == "" {
			continue
		}
		out = append(out, agentproto.ReasoningEffortOption{
			ReasoningEffort: effort,
			Description:     strings.TrimSpace(option.Name),
		})
	}
	return out
}
