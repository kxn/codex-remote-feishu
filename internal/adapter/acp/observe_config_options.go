package acp

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func (t *Translator) observeConfigOptionUpdate(sessionID string, update map[string]any) []agentproto.Event {
	if rawList := xutil.MapsFromAny(update["configOptions"]); len(rawList) > 0 {
		return t.applyConfigOptionsListUpdate(sessionID, rawList)
	}
	option, _ := update["configOption"].(map[string]any)
	if option == nil {
		option, _ = update["option"].(map[string]any)
	}
	if option == nil {
		t.Debugf("%s config_option_update session=%s payload=%s", t.dialectPrefix(), sessionID, xutil.CompactJSON(update))
		return nil
	}
	session := t.sessions[sessionID]
	session.ID = sessionID
	session.CWD = t.canonicalCWD(session.CWD, t.workspaceRoot)
	session.ConfigOptions = upsertConfigOption(session.ConfigOptions, option)
	state := parseConfigOptionsForDialect(t.dialect, session.ConfigOptions)
	session.ModelConfigID = state.ModelConfigID
	session.EffortConfigID = state.EffortConfigID
	session.ModeConfigID = state.ModeConfigID
	session.ModelOptions = state.ModelOptions
	session.EffortOptions = state.EffortOptions
	session.CurrentModel = state.CurrentModel
	session.CurrentMode = state.CurrentMode
	session.ModeOptions = state.ModeOptions
	session.CurrentEffort = state.CurrentEffort
	optionKind := configOptionKind(option)
	refreshModelSupportedEfforts(t.dialect, &session, optionKind == "thought_level")
	t.sessions[sessionID] = session
	t.Debugf("%s config_option_update session=%s option=%s", t.dialectPrefix(), sessionID, xutil.CompactJSON(option))
	var events []agentproto.Event
	switch optionKind {
	case "model":
		if settingsEvent, ok := threadSettingsEventForCurrentModel(sessionID, session); ok {
			events = append(events, settingsEvent)
		}
	case "mode":
		if settingsEvent, ok := threadSettingsEventForCurrentMode(sessionID, session); ok {
			events = append(events, settingsEvent)
		}
	case "thought_level":
		if settingsEvent, ok := threadSettingsEventForCurrentEffort(sessionID, session); ok {
			events = append(events, settingsEvent)
		}
	}
	if (t.cachesModelCatalog() && len(session.ModelOptions) > 0) || optionKind == "thought_level" || len(acpReasoningEffortCatalogOptions(t.dialect, session.EffortOptions)) > 0 {
		if catalogEvent, ok := modelCatalogEventForConfigOptions(t.dialect, session, ""); ok {
			t.cacheModelCatalogEvent(catalogEvent)
			events = append(events, catalogEvent)
		}
	}
	return events
}

func threadSettingsEventForCurrentModel(sessionID string, session sessionState) (agentproto.Event, bool) {
	settings := agentproto.NormalizeThreadSettingsUpdate(&agentproto.ThreadSettingsUpdate{
		ThreadID:        sessionID,
		Model:           session.CurrentModel,
		ReasoningEffort: session.CurrentEffort,
	})
	if settings == nil {
		return agentproto.Event{}, false
	}
	return agentproto.Event{
		Kind:           agentproto.EventThreadSettingsUpdated,
		ThreadID:       sessionID,
		ThreadSettings: settings,
	}, true
}

func threadSettingsEventForCurrentEffort(sessionID string, session sessionState) (agentproto.Event, bool) {
	settings := agentproto.NormalizeThreadSettingsUpdate(&agentproto.ThreadSettingsUpdate{
		ThreadID:        sessionID,
		Model:           session.CurrentModel,
		ReasoningEffort: session.CurrentEffort,
	})
	if settings == nil {
		return agentproto.Event{}, false
	}
	return agentproto.Event{
		Kind:           agentproto.EventThreadSettingsUpdated,
		ThreadID:       sessionID,
		ThreadSettings: settings,
	}, true
}

func threadSettingsEventForCurrentMode(sessionID string, session sessionState) (agentproto.Event, bool) {
	planMode := feishuPlanModeForOpenCodeACPMode(session.CurrentMode)
	if planMode == "" {
		return agentproto.Event{}, false
	}
	return agentproto.Event{
		Kind:     agentproto.EventThreadSettingsUpdated,
		ThreadID: sessionID,
		PlanMode: planMode,
	}, true
}

func feishuPlanModeForOpenCodeACPMode(value string) string {
	trimmed := strings.TrimSpace(value)
	switch strings.ToLower(trimmed) {
	case "plan", "on":
		return "on"
	case "build", "off", "default", "accept-edits", "auto":
		return "off"
	default:
		return trimmed
	}
}

func (t *Translator) observeCurrentModeUpdate(sessionID string, update map[string]any) []agentproto.Event {
	mode := strings.TrimSpace(xutil.FirstNonEmpty(
		xutil.LookupStringFromAny(update["currentMode"]),
		xutil.LookupStringFromAny(update["mode"]),
		xutil.LookupStringFromAny(update["value"]),
	))
	var events []agentproto.Event
	if mode != "" {
		session := t.sessions[sessionID]
		session.ID = sessionID
		session.CWD = t.canonicalCWD(session.CWD, t.workspaceRoot)
		session.CurrentMode = mode
		t.sessions[sessionID] = session
		if modeEvent, ok := threadSettingsEventForCurrentMode(sessionID, session); ok {
			events = append(events, modeEvent)
		}
	}
	t.Debugf("%s current_mode_update session=%s payload=%s", t.dialectPrefix(), sessionID, xutil.CompactJSON(update))
	return events
}

func (t *Translator) updateUsage(sessionID string, last agentproto.TokenUsageBreakdown) agentproto.Event {
	usage := t.threadUsage[sessionID]
	if usage == nil {
		usage = &agentproto.ThreadTokenUsage{}
	}
	usage.Last = last
	return t.appendTotalUsage(sessionID, usage, last)
}

// updatePromptTurnUsage merges session/prompt response usage into thread totals while
// preserving Antigravity's latest per-call context window occupancy from usage_update.
func (t *Translator) updatePromptTurnUsage(sessionID string, turnUsage agentproto.TokenUsageBreakdown) agentproto.Event {
	usage := t.threadUsage[sessionID]
	if usage == nil {
		usage = &agentproto.ThreadTokenUsage{}
	}
	if !t.isAntigravity() || usage.Last.TotalTokens <= 0 {
		usage.Last = turnUsage
	}
	return t.appendTotalUsage(sessionID, usage, turnUsage)
}

func (t *Translator) appendTotalUsage(sessionID string, usage *agentproto.ThreadTokenUsage, delta agentproto.TokenUsageBreakdown) agentproto.Event {
	usage.Total.InputTokens += delta.InputTokens
	usage.Total.CachedInputTokens += delta.CachedInputTokens
	usage.Total.OutputTokens += delta.OutputTokens
	usage.Total.ReasoningOutputTokens += delta.ReasoningOutputTokens
	usage.Total.TotalTokens += delta.TotalTokens
	t.threadUsage[sessionID] = usage
	return agentproto.Event{
		Kind:       agentproto.EventThreadTokenUsageUpdated,
		ThreadID:   sessionID,
		TokenUsage: agentproto.CloneThreadTokenUsage(usage),
	}
}

func (t *Translator) cacheModelCatalogEvent(event agentproto.Event) {
	if t == nil || !t.cachesModelCatalog() || event.ModelCatalog == nil || len(event.ModelCatalog.Entries) == 0 {
		return
	}
	t.lastModelCatalog = agentproto.CloneModelCatalogSnapshot(event.ModelCatalog)
}
