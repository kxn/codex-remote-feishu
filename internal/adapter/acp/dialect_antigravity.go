package acp

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	"github.com/kxn/codex-remote-feishu/internal/pathcompare"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

// Dialect selects backend-specific ACP extensions and field mappings while
// preserving shared JSON-RPC transport, tool streaming, and permission cards.
type Dialect string

const (
	DialectOpenCode    Dialect = "opencode"
	DialectAntigravity Dialect = "antigravity"
	DialectDeepSeek    Dialect = "deepseek"
)

const antigravityReadOnlyReviewSystemPrompt = "STRICT READ-ONLY CODE REVIEW MODE: Inspect the repository and the provided changes only. Do not modify, create, or delete files, and do not run mutating shell commands or external side-effect tools. Report findings ordered by severity with file paths and line references, then summarize remaining test gaps."

// TranslatorOptions configures dialect and launch-time defaults on an ACP Translator.
type TranslatorOptions struct {
	Dialect             Dialect
	ProbeCWD            string
	PromptInjectionMode string
	AppendSystemPrompt  string
	InitialProvider     string
	InitialModel        string
	InitialEffort       string
	InitialMode         string
}

func normalizeTranslatorPromptInjectionMode(value string) string {
	if normalized := config.NormalizeAntigravityPromptInjectionMode(value); normalized != "" {
		return normalized
	}
	return config.AntigravityPromptInjectionRuleFile
}

type serverCapabilities struct {
	Initialized        bool
	LoadSession        bool
	Resume             bool
	List               bool
	Close              bool
	Fork               bool
	HTTPMCP            bool
	SystemPromptAppend bool
}

func normalizeDialect(d Dialect) Dialect {
	switch strings.ToLower(strings.TrimSpace(string(d))) {
	case string(DialectAntigravity), "agy":
		return DialectAntigravity
	case string(DialectDeepSeek), "dsh":
		return DialectDeepSeek
	default:
		return DialectOpenCode
	}
}

func (t *Translator) isAntigravity() bool {
	return t != nil && normalizeDialect(t.dialect) == DialectAntigravity
}

func (t *Translator) isDeepSeek() bool {
	return t != nil && normalizeDialect(t.dialect) == DialectDeepSeek
}

func (t *Translator) cachesModelCatalog() bool {
	return t.isAntigravity() || t.isDeepSeek()
}

func (t *Translator) dialectLabel() string {
	switch {
	case t.isAntigravity():
		return "Antigravity"
	case t.isDeepSeek():
		return "DeepSeek Harness"
	default:
		return "OpenCode"
	}
}

func (t *Translator) dialectPrefix() string {
	switch {
	case t.isAntigravity():
		return "antigravity"
	case t.isDeepSeek():
		return "deepseek"
	default:
		return "opencode"
	}
}

func (t *Translator) dialectFocusSource() string {
	switch {
	case t.isAntigravity():
		return "antigravity_acp"
	case t.isDeepSeek():
		return "deepseek_acp"
	default:
		return "opencode_acp"
	}
}

func (t *Translator) dialectErrorCode(suffix string) string {
	return t.dialectPrefix() + "_" + strings.TrimPrefix(strings.TrimSpace(suffix), "_")
}

func (t *Translator) observeInitializeResponse(payload map[string]any) {
	if t == nil || payload == nil {
		return
	}
	caps, _ := payload["agentCapabilities"].(map[string]any)
	sc := serverCapabilities{Initialized: true}
	if caps != nil {
		if v, ok := caps["loadSession"].(bool); ok && v {
			sc.LoadSession = true
		} else if v, ok := caps["load_session"].(bool); ok && v {
			sc.LoadSession = true
		}
		if sessCaps, _ := mapAny(caps, "sessionCapabilities", "session_capabilities"); sessCaps != nil {
			_, sc.Resume = sessCaps["resume"]
			if _, ok := sessCaps["load"]; ok {
				sc.LoadSession = true
			}
			_, sc.List = sessCaps["list"]
			_, sc.Close = sessCaps["close"]
			_, sc.Fork = sessCaps["fork"]
		}
		if mcpCaps, _ := mapAny(caps, "mcpCapabilities", "mcp_capabilities"); mcpCaps != nil {
			if httpAllowed, ok := mcpCaps["http"].(bool); ok {
				sc.HTTPMCP = httpAllowed
			}
		}
		if meta, _ := caps["_meta"].(map[string]any); meta != nil {
			if agyMeta, _ := meta["antigravity"].(map[string]any); agyMeta != nil {
				if sysPrompt, _ := agyMeta["systemPrompt"].(map[string]any); sysPrompt != nil {
					if appendAllowed, ok := sysPrompt["append"].(bool); ok {
						sc.SystemPromptAppend = appendAllowed
					}
				}
			}
		}
	}
	t.serverCaps = sc
}

func mapAny(root map[string]any, keys ...string) (map[string]any, bool) {
	for _, key := range keys {
		if sub, ok := root[key].(map[string]any); ok && sub != nil {
			return sub, true
		}
	}
	return nil, false
}

func (t *Translator) allowsSystemPromptAppend() bool {
	return t != nil && t.isAntigravity() && t.promptInjectionMode == "system_prompt_append"
}

func (t *Translator) effectiveAppendSystemPrompt(purpose agentproto.PromptPurpose) string {
	if !t.allowsSystemPromptAppend() {
		return ""
	}
	if t.serverCaps.Initialized && !t.serverCaps.SystemPromptAppend {
		return ""
	}
	base := strings.TrimSpace(t.appendSystemPrompt)
	if purpose != agentproto.PromptPurposeReview {
		return base
	}
	if base == "" {
		return antigravityReadOnlyReviewSystemPrompt
	}
	return base + "\n\n" + antigravityReadOnlyReviewSystemPrompt
}

func (t *Translator) applySessionMetaParams(params map[string]any, purpose agentproto.PromptPurpose) {
	if params == nil {
		return
	}
	appendText := t.effectiveAppendSystemPrompt(purpose)
	if appendText == "" {
		return
	}
	params["_meta"] = map[string]any{
		"antigravity": map[string]any{
			"systemPrompt": map[string]any{
				"append": appendText,
			},
		},
	}
}

func (t *Translator) parseSessionStateFromPayload(existing sessionState, payload map[string]any) sessionState {
	rawConfigOptions := xutil.MapsFromAny(payload["configOptions"])
	state := parseConfigOptionsForDialect(t.dialect, rawConfigOptions)
	if len(state.ModelOptions) != 0 || state.ModelConfigID != "" {
		existing.ModelConfigID = state.ModelConfigID
		existing.ModelOptions = state.ModelOptions
		existing.CurrentModel = state.CurrentModel
	}
	if len(state.EffortOptions) != 0 || state.EffortConfigID != "" {
		existing.EffortConfigID = state.EffortConfigID
		existing.EffortOptions = state.EffortOptions
		existing.CurrentEffort = state.CurrentEffort
	} else if t.isDeepSeek() && len(rawConfigOptions) > 0 {
		existing.EffortConfigID = ""
		existing.EffortOptions = nil
		existing.CurrentEffort = ""
	}
	if len(state.ModeOptions) != 0 || state.ModeConfigID != "" {
		existing.ModeConfigID = state.ModeConfigID
		existing.ModeOptions = state.ModeOptions
		existing.CurrentMode = state.CurrentMode
	}
	if modelsBlock, _ := payload["models"].(map[string]any); modelsBlock != nil {
		combined := parseCombinedModels(modelsBlock["availableModels"])
		if len(combined) != 0 {
			existing.AvailableCombinedModels = combined
		}
		if currentCombined := strings.TrimSpace(xutil.LookupStringFromAny(modelsBlock["currentModelId"])); currentCombined != "" {
			existing.CurrentCombinedModel = currentCombined
		}
		if len(existing.ModelOptions) == 0 && len(existing.AvailableCombinedModels) != 0 {
			existing.ModelOptions = append([]modelOption(nil), existing.AvailableCombinedModels...)
		}
		existing.ModelSupportedEfforts = aggregateModelSupportedEfforts(t.dialect, existing.ModelOptions, existing.AvailableCombinedModels)
		if existing.CurrentModel == "" && existing.CurrentCombinedModel != "" {
			base, effort := splitCombinedModelID(t.dialect, existing.CurrentCombinedModel, existing.ModelOptions)
			existing.CurrentModel = xutil.FirstNonEmpty(base, existing.CurrentCombinedModel)
			if existing.CurrentEffort == "" && effort != "" {
				existing.CurrentEffort = effort
			}
		}
	}
	refreshModelSupportedEfforts(t.dialect, &existing, len(state.EffortOptions) != 0)
	if modesBlock, _ := payload["modes"].(map[string]any); modesBlock != nil {
		if currentMode := strings.TrimSpace(xutil.LookupStringFromAny(modesBlock["currentModeId"])); currentMode != "" && existing.CurrentMode == "" {
			existing.CurrentMode = currentMode
		}
		if len(existing.ModeOptions) == 0 {
			for _, item := range xutil.MapsFromAny(modesBlock["availableModes"]) {
				if id := strings.TrimSpace(xutil.LookupStringFromAny(item["id"])); id != "" {
					existing.ModeOptions = append(existing.ModeOptions, id)
				}
			}
		}
	}
	return existing
}

func parseCombinedModels(value any) []modelOption {
	items := xutil.MapsFromAny(value)
	out := make([]modelOption, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		id := strings.TrimSpace(xutil.FirstNonEmpty(
			xutil.LookupStringFromAny(item["modelId"]),
			xutil.LookupStringFromAny(item["value"]),
			xutil.LookupStringFromAny(item["id"]),
		))
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, modelOption{
			Value:       id,
			Name:        strings.TrimSpace(xutil.LookupStringFromAny(item["name"])),
			Description: strings.TrimSpace(xutil.LookupStringFromAny(item["description"])),
		})
	}
	return out
}

func aggregateModelSupportedEfforts(dialect Dialect, baseModels []modelOption, combinedModels []modelOption) map[string][]reasoningEffortOption {
	if len(baseModels) == 0 || len(combinedModels) == 0 {
		return nil
	}
	result := make(map[string][]reasoningEffortOption, len(baseModels))
	for _, combined := range combinedModels {
		base, effort := splitCombinedModelID(dialect, combined.Value, baseModels)
		if base == "" || effort == "" {
			continue
		}
		existing := result[base]
		duplicate := false
		for _, opt := range existing {
			if opt.Value == effort {
				duplicate = true
				break
			}
		}
		if !duplicate {
			result[base] = append(existing, reasoningEffortOption{
				Value: effort,
				Name:  effortDisplayName(effort),
			})
		}
	}
	return result
}

func refreshModelSupportedEfforts(dialect Dialect, session *sessionState, mergeLiveCurrentEfforts bool) {
	if session == nil {
		return
	}
	if len(session.ModelSupportedEfforts) == 0 && len(session.AvailableCombinedModels) > 0 {
		session.ModelSupportedEfforts = aggregateModelSupportedEfforts(dialect, session.ModelOptions, session.AvailableCombinedModels)
	}
	if !mergeLiveCurrentEfforts || normalizeDialect(dialect) != DialectAntigravity {
		return
	}
	currentModel := strings.TrimSpace(session.CurrentModel)
	if currentModel == "" || session.ModelSupportedEfforts == nil {
		return
	}
	canonical := canonicalModelOptionValue(currentModel, session.ModelOptions)
	if canonical == "" {
		canonical = currentModel
	}
	if len(session.EffortOptions) == 0 {
		delete(session.ModelSupportedEfforts, canonical)
		return
	}
	cloned := make([]reasoningEffortOption, len(session.EffortOptions))
	copy(cloned, session.EffortOptions)
	session.ModelSupportedEfforts[canonical] = cloned
}

func canonicalModelOptionValue(model string, options []modelOption) string {
	model = strings.TrimSpace(model)
	for _, opt := range options {
		if strings.EqualFold(opt.Value, model) {
			return opt.Value
		}
	}
	return ""
}

func splitCombinedModelID(dialect Dialect, combinedID string, baseModels []modelOption) (base string, effort string) {
	combinedID = strings.TrimSpace(combinedID)
	if combinedID == "" {
		return "", ""
	}
	lastDash := strings.LastIndexByte(combinedID, '-')
	if lastDash > 0 && lastDash+1 < len(combinedID) {
		suffix := normalizeACPReasoningEffort(dialect, combinedID[lastDash+1:])
		if suffix != "" {
			prefix := combinedID[:lastDash]
			for _, bm := range baseModels {
				if strings.EqualFold(bm.Value, prefix) {
					return bm.Value, suffix
				}
			}
		}
	}
	for _, bm := range baseModels {
		if strings.EqualFold(bm.Value, combinedID) {
			return bm.Value, ""
		}
	}
	return "", ""
}

func effortDisplayName(effort string) string {
	switch effort {
	case "off":
		return "Off"
	case "minimal":
		return "Minimal"
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh":
		return "Extra"
	case "max":
		return "Max"
	default:
		return effort
	}
}

func (t *Translator) buildPromptConfigSequence(session sessionState, command agentproto.Command) ([]configOptionSet, error) {
	if t.isDeepSeek() {
		return t.buildDeepSeekPromptConfigSequence(session, command)
	}
	if !t.isAntigravity() {
		return t.buildOpenCodePromptConfigSequence(command, session)
	}
	sequence := make([]configOptionSet, 0, 3)
	modelCfgID := xutil.FirstNonEmpty(session.ModelConfigID, "model")
	effortCfgID := xutil.FirstNonEmpty(session.EffortConfigID, "thought_level")
	modeCfgID := xutil.FirstNonEmpty(session.ModeConfigID, "mode")

	explicitModel := strings.TrimSpace(command.Overrides.Model)
	explicitEffort := strings.TrimSpace(command.Overrides.ReasoningEffort)
	fromInitialModel := false
	fromInitialEffort := false
	if explicitModel == "" && strings.TrimSpace(t.initialModel) != "" && !t.initialModelApplied[session.ID] {
		explicitModel = strings.TrimSpace(t.initialModel)
		fromInitialModel = true
	}
	if explicitEffort == "" && strings.TrimSpace(t.initialEffort) != "" && !t.initialEffortApplied[session.ID] {
		explicitEffort = strings.TrimSpace(t.initialEffort)
		fromInitialEffort = true
	}

	resolvedModel, resolvedEffort, err := resolveAntigravityModelAndEffort(t.dialect, session, explicitModel, explicitEffort, fromInitialModel)
	if err != nil {
		return nil, err
	}
	if resolvedModel != "" && !strings.EqualFold(resolvedModel, strings.TrimSpace(session.CurrentModel)) {
		sequence = append(sequence, configOptionSet{ID: modelCfgID, Value: resolvedModel, FromInitial: fromInitialModel})
	}
	if resolvedEffort != "" {
		normalizedEffort := normalizeACPReasoningEffort(t.dialect, resolvedEffort)
		if normalizedEffort == "" {
			return nil, fmt.Errorf("unsupported Antigravity reasoning effort %q", resolvedEffort)
		}
		if !strings.EqualFold(normalizedEffort, strings.TrimSpace(session.CurrentEffort)) || resolvedModel != "" {
			sequence = append(sequence, configOptionSet{ID: effortCfgID, Value: normalizedEffort, FromInitial: fromInitialEffort})
		}
	}

	targetMode, shouldSetMode, err := antigravityACPModeForCommand(session, command, t.initialMode)
	if err != nil {
		return nil, err
	}
	if shouldSetMode && !strings.EqualFold(targetMode, strings.TrimSpace(session.CurrentMode)) {
		sequence = append(sequence, configOptionSet{ID: modeCfgID, Value: targetMode})
	}
	if fromInitialModel && session.ID != "" {
		if t.initialModelApplied == nil {
			t.initialModelApplied = map[string]bool{}
		}
		t.initialModelApplied[session.ID] = true
	}
	if fromInitialEffort && session.ID != "" {
		if t.initialEffortApplied == nil {
			t.initialEffortApplied = map[string]bool{}
		}
		t.initialEffortApplied[session.ID] = true
	}
	return sequence, nil
}

func resolveAntigravityModelAndEffort(dialect Dialect, session sessionState, requestedModel, requestedEffort string, strictExist bool) (string, string, error) {
	requestedModel = strings.TrimSpace(requestedModel)
	requestedEffort = strings.TrimSpace(requestedEffort)
	if requestedModel == "" || strings.EqualFold(requestedModel, "default") {
		return "", requestedEffort, nil
	}
	for _, opt := range session.ModelOptions {
		if strings.EqualFold(opt.Value, requestedModel) {
			return opt.Value, requestedEffort, nil
		}
	}
	if base, suffixEffort := splitCombinedModelID(dialect, requestedModel, session.ModelOptions); base != "" && combinedModelSupported(session, base, requestedModel, suffixEffort) {
		if requestedEffort == "" {
			requestedEffort = suffixEffort
		}
		return base, requestedEffort, nil
	}
	for _, opt := range session.AvailableCombinedModels {
		if strings.EqualFold(opt.Value, requestedModel) {
			return opt.Value, requestedEffort, nil
		}
	}
	if strictExist || len(session.ModelOptions) > 0 || len(session.AvailableCombinedModels) > 0 {
		available := make([]string, 0, len(session.ModelOptions))
		for _, opt := range session.ModelOptions {
			available = append(available, opt.Value)
		}
		if len(available) == 0 {
			for _, opt := range session.AvailableCombinedModels {
				available = append(available, opt.Value)
			}
		}
		return "", "", agentproto.ErrorInfo{
			Severity:  agentproto.ErrorSeverityError,
			Code:      "antigravity_model_unavailable",
			Message:   fmt.Sprintf("Antigravity model %q is not available for the signed-in account (available: %s)", requestedModel, strings.Join(available, ", ")),
			Retryable: false,
		}.Normalize()
	}
	return requestedModel, requestedEffort, nil
}

func combinedModelSupported(session sessionState, base, requestedModel, suffixEffort string) bool {
	if len(session.AvailableCombinedModels) == 0 {
		return true
	}
	for _, opt := range session.AvailableCombinedModels {
		if strings.EqualFold(opt.Value, requestedModel) {
			return true
		}
	}
	for _, opt := range session.ModelSupportedEfforts[base] {
		if strings.EqualFold(opt.Value, suffixEffort) {
			return true
		}
	}
	return false
}

func antigravityACPModeForCommand(session sessionState, command agentproto.Command, defaultMode string) (string, bool, error) {
	if command.Target.Purpose == agentproto.PromptPurposeReview {
		if len(session.ModeOptions) > 0 && !containsConfigOption(session.ModeOptions, "plan") {
			return "", false, fmt.Errorf("antigravity session does not expose plan mode for read-only review")
		}
		return "plan", true, nil
	}
	switch strings.ToLower(strings.TrimSpace(command.Overrides.PlanMode)) {
	case "on", "plan":
		return "plan", true, nil
	case "off":
		// When plan mode is explicitly cleared (or switched off), restore the configured access mode.
		if mode, ok := antigravityACPModeForAccess(command.Overrides.AccessMode); ok {
			return mode, true, nil
		}
		if strings.EqualFold(strings.TrimSpace(session.CurrentMode), "plan") {
			if fallback := strings.TrimSpace(defaultMode); fallback != "" {
				return fallback, true, nil
			}
			return "default", true, nil
		}
	}
	if mode, ok := antigravityACPModeForAccess(command.Overrides.AccessMode); ok {
		return mode, true, nil
	}
	if fallback := strings.TrimSpace(defaultMode); fallback != "" && strings.TrimSpace(session.CurrentMode) == "" {
		return fallback, true, nil
	}
	return "", false, nil
}

func antigravityACPModeForAccess(accessMode string) (string, bool) {
	switch agentproto.NormalizeAccessMode(accessMode) {
	case agentproto.AccessModeFullAccess:
		// Full access is enforced by `--dangerously-skip-permissions`; reset mode out of `plan` if needed.
		return "default", true
	case agentproto.AccessModeAuto:
		return "auto", true
	case agentproto.AccessModeAcceptEdits:
		return "accept-edits", true
	case agentproto.AccessModeConfirm:
		return "default", true
	default:
		if strings.EqualFold(strings.TrimSpace(accessMode), "default") {
			return "default", true
		}
		return "", false
	}
}

func (t *Translator) translateTurnSteer(command agentproto.Command) (Result, error) {
	if !t.isAntigravity() {
		return Result{}, agentproto.ErrorInfo{
			Code:             t.dialectErrorCode("steer_not_supported"),
			Layer:            "wrapper",
			Stage:            "translate_command",
			Operation:        string(command.Kind),
			Message:          fmt.Sprintf("%s runtime 当前不支持把补充输入并入 active turn。", t.dialectLabel()),
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		}
	}
	sessionID := xutil.FirstNonEmpty(strings.TrimSpace(command.Target.ThreadID), t.currentSessionID)
	turn := t.activeTurns[sessionID]
	if sessionID == "" || turn == nil || turn.Completed {
		return Result{}, agentproto.ErrorInfo{
			Code:             "antigravity_turn_not_active",
			Layer:            "wrapper",
			Stage:            "translate_command",
			Operation:        string(command.Kind),
			Message:          "当前没有进行中的 Antigravity 执行轮，无法插话并入。",
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         sessionID,
			TurnID:           command.Target.TurnID,
		}.Normalize()
	}
	content, err := t.buildPromptContent(command.Prompt.Inputs)
	if err != nil {
		return Result{}, err
	}
	requestID := t.NextRequest("session-steer-prompt")
	if turn.PendingPromptRequests == nil {
		turn.PendingPromptRequests = map[string]bool{}
	}
	if turn.SteerPromptRequests == nil {
		turn.SteerPromptRequests = map[string]bool{}
	}
	turn.PendingPromptRequests[requestID] = true
	turn.SteerPromptRequests[requestID] = true
	t.pendingRPC[requestID] = pendingRPC{
		Kind:      "session/prompt",
		RequestID: requestID,
		SessionID: sessionID,
		Command:   command,
		Turn:      turn,
		IsSteer:   true,
	}
	frame, err := marshalLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      requestID,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sessionID,
			"prompt":    content,
		},
	})
	if err != nil {
		delete(turn.PendingPromptRequests, requestID)
		delete(turn.SteerPromptRequests, requestID)
		delete(t.pendingRPC, requestID)
		return Result{}, err
	}
	return Result{OutboundToChild: [][]byte{frame}}, nil
}

func (t *Translator) translateThreadCompactStart(command agentproto.Command) (Result, error) {
	if !t.isAntigravity() {
		return Result{}, agentproto.ErrorInfo{
			Code:             t.dialectErrorCode("command_not_supported_yet"),
			Layer:            "wrapper",
			Stage:            "translate_command",
			Operation:        string(command.Kind),
			Message:          fmt.Sprintf("当前 %s runtime 尚未支持该命令。", t.dialectLabel()),
			SurfaceSessionID: command.Origin.Surface,
			CommandID:        command.CommandID,
			ThreadID:         command.Target.ThreadID,
			TurnID:           command.Target.TurnID,
		}
	}
	compactCmd := command
	compactCmd.Kind = agentproto.CommandPromptSend
	compactCmd.Prompt = agentproto.Prompt{
		Inputs: []agentproto.Input{{
			Type: agentproto.InputText,
			Text: "/compact",
		}},
	}
	return t.translatePromptSend(compactCmd)
}

func (t *Translator) translateSessionClose(command agentproto.Command) (Result, error) {
	sessionID := strings.TrimSpace(xutil.FirstNonEmpty(command.Target.ThreadID, t.currentSessionID))
	if sessionID == "" {
		return Result{}, nil
	}
	requestID := t.NextRequest("session-close")
	t.pendingRPC[requestID] = pendingRPC{
		Kind:      "session/close",
		RequestID: requestID,
		SessionID: sessionID,
		Command:   command,
	}
	frame, err := marshalLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      requestID,
		"method":  "session/close",
		"params": map[string]any{
			"sessionId": sessionID,
		},
	})
	if err != nil {
		delete(t.pendingRPC, requestID)
		return Result{}, err
	}
	outbound := append(t.cancelPendingPermissionsForSession(sessionID), frame)
	delete(t.openSessions, sessionID)
	delete(t.sessions, sessionID)
	delete(t.activeTurns, sessionID)
	delete(t.writeApprovals, sessionID)
	if t.currentSessionID == sessionID {
		t.currentSessionID = ""
	}
	return Result{OutboundToChild: outbound}, nil
}

func evalSymlinksOrNative(path string) string {
	cleaned := pathcanon.Native(path)
	if cleaned == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && strings.TrimSpace(resolved) != "" {
		return pathcanon.Native(resolved)
	}
	return cleaned
}

func (t *Translator) filterSessionListCWDAllowed(cwd string) bool {
	if (!t.isAntigravity() && !t.isDeepSeek()) || strings.TrimSpace(t.workspaceRoot) == "" {
		return true
	}
	cleanCWD := pathcanon.Native(cwd)
	if cleanCWD == "" {
		return false
	}
	if pathcompare.SameCleanPlatformPath(cleanCWD, t.workspaceRoot) {
		return true
	}
	return pathcompare.SameCleanPlatformPath(evalSymlinksOrNative(cleanCWD), evalSymlinksOrNative(t.workspaceRoot))
}

func (t *Translator) projectUsageUpdateEvent(sessionID string, update map[string]any) []agentproto.Event {
	used := xutil.LookupIntFromAny(update["used"])
	size := xutil.LookupIntFromAny(update["size"])
	if used == 0 && size == 0 {
		return nil
	}
	t.Debugf("%s usage_update session=%s used=%d size=%d payload=%s", t.dialectPrefix(), sessionID, used, size, xutil.CompactJSON(update))
	if !t.cachesModelCatalog() {
		return nil
	}
	usage := t.threadUsage[sessionID]
	if usage == nil {
		usage = &agentproto.ThreadTokenUsage{}
	}
	if size > 0 {
		window := size
		usage.ModelContextWindow = &window
	}
	if used > 0 {
		usage.Last.TotalTokens = used
	}
	t.threadUsage[sessionID] = usage
	return []agentproto.Event{{
		Kind:       agentproto.EventThreadTokenUsageUpdated,
		ThreadID:   sessionID,
		TokenUsage: agentproto.CloneThreadTokenUsage(usage),
	}}
}

func applyConfigOptionSetToSession(dialect Dialect, session sessionState, set configOptionSet) sessionState {
	switch {
	case strings.EqualFold(set.ID, session.ModelConfigID) || strings.EqualFold(set.ID, "model"):
		session.CurrentModel = set.Value
	case isEffortConfigID(set.ID, session.EffortConfigID):
		session.CurrentEffort = normalizeACPReasoningEffort(dialect, set.Value)
	case strings.EqualFold(set.ID, session.ModeConfigID) || strings.EqualFold(set.ID, "mode"):
		session.CurrentMode = set.Value
	}
	return session
}

func configOptionKind(option map[string]any) string {
	category := strings.ToLower(strings.TrimSpace(xutil.LookupStringFromAny(option["category"])))
	id := strings.ToLower(strings.TrimSpace(xutil.LookupStringFromAny(option["id"])))
	switch category {
	case "model", "mode", "thought_level":
		return category
	case "thinking_level", "effort", "reasoning", "reasoning_effort":
		return "thought_level"
	}
	switch id {
	case "model":
		return "model"
	case "mode":
		return "mode"
	case "effort", "thought_level", "thinking_level", "reasoning_effort":
		return "thought_level"
	default:
		return id
	}
}
