package acp

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

// DeepSeekBaseACPArgs returns the canonical base CLI arguments required when
// launching `dsh` in ACP server mode.
func DeepSeekBaseACPArgs() []string {
	return []string{"--profile", "acp"}
}

// ParseDeepSeekSessionCatalog parses a DeepSeek Harness ACP `session/new`
// payload into the canonical model catalog shared by ACP translation and
// admin model discovery.
func ParseDeepSeekSessionCatalog(payload map[string]any) AntigravitySessionCatalog {
	catalog := AntigravitySessionCatalog{
		Models: []AntigravityModelCatalogEntry{},
	}
	if payload == nil {
		return catalog
	}
	session := (&Translator{dialect: DialectDeepSeek}).parseSessionStateFromPayload(sessionState{}, payload)
	catalog.DefaultModel = strings.TrimSpace(session.CurrentModel)
	catalog.DefaultEffort = strings.TrimSpace(session.CurrentEffort)
	efforts := make([]string, 0, len(session.EffortOptions))
	for _, opt := range session.EffortOptions {
		if val := strings.TrimSpace(opt.Value); val != "" {
			efforts = append(efforts, val)
		}
	}
	for _, opt := range session.ModelOptions {
		entry := AntigravityModelCatalogEntry{
			ID:          strings.TrimSpace(opt.Value),
			Name:        strings.TrimSpace(opt.Name),
			Description: strings.TrimSpace(opt.Description),
		}
		if len(efforts) > 0 && strings.EqualFold(entry.ID, catalog.DefaultModel) {
			entry.Efforts = append([]string(nil), efforts...)
		}
		catalog.Models = append(catalog.Models, entry)
	}
	return catalog
}

func parseDeepSeekModelTuple(raw string) (provider, model string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") {
		return "", "", false
	}
	var tuple []string
	if err := json.Unmarshal([]byte(trimmed), &tuple); err != nil || len(tuple) != 2 {
		return "", "", false
	}
	provider = strings.TrimSpace(tuple[0])
	model = strings.TrimSpace(tuple[1])
	if model == "" {
		return "", "", false
	}
	return provider, model, true
}

func deepSeekReadableModelName(opt modelOption) string {
	if provider, model, ok := parseDeepSeekModelTuple(opt.Value); ok {
		if provider != "" {
			return provider + "/" + model
		}
		return model
	}
	return xutil.FirstNonEmpty(opt.Value, opt.Name)
}

func parseModelOptionsForDialect(dialect Dialect, value any) []modelOption {
	if normalizeDialect(dialect) != DialectDeepSeek {
		return parseModelOptions(value)
	}
	items := xutil.MapsFromAny(value)
	out := make([]modelOption, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	appendOption := func(item map[string]any, groupLabel string) {
		val := strings.TrimSpace(xutil.LookupStringFromAny(item["value"]))
		if val == "" {
			return
		}
		if _, dup := seen[val]; dup {
			return
		}
		seen[val] = struct{}{}
		desc := strings.TrimSpace(xutil.LookupStringFromAny(item["description"]))
		if desc == "" {
			desc = strings.TrimSpace(groupLabel)
		}
		out = append(out, modelOption{
			Value:       val,
			Name:        strings.TrimSpace(xutil.LookupStringFromAny(item["name"])),
			Description: desc,
		})
	}
	for _, item := range items {
		if _, hasValue := item["value"]; hasValue {
			appendOption(item, "")
			continue
		}
		groupLabel := strings.TrimSpace(xutil.FirstNonEmpty(
			xutil.LookupStringFromAny(item["name"]),
			xutil.LookupStringFromAny(item["group"]),
		))
		for _, child := range flattenOptionItems(item["options"]) {
			appendOption(child, groupLabel)
		}
	}
	return out
}

func resolveDeepSeekModelValue(session sessionState, requestedModel, preferredProvider string, strictExist bool) (string, error) {
	requestedModel = strings.TrimSpace(requestedModel)
	preferredProvider = strings.TrimSpace(preferredProvider)
	if requestedModel == "" || strings.EqualFold(requestedModel, "default") {
		return "", nil
	}
	for _, opt := range session.ModelOptions {
		if strings.EqualFold(opt.Value, requestedModel) {
			return opt.Value, nil
		}
	}
	for _, opt := range session.ModelOptions {
		provider, model, ok := parseDeepSeekModelTuple(opt.Value)
		if ok && provider != "" && strings.EqualFold(provider+"/"+model, requestedModel) {
			return opt.Value, nil
		}
	}
	var bareMatches []modelOption
	for _, opt := range session.ModelOptions {
		_, model, ok := parseDeepSeekModelTuple(opt.Value)
		if ok && strings.EqualFold(model, requestedModel) {
			bareMatches = append(bareMatches, opt)
		}
	}
	if len(bareMatches) > 0 {
		currentProvider, _, _ := parseDeepSeekModelTuple(session.CurrentModel)
		for _, pref := range []string{preferredProvider, currentProvider} {
			if pref == "" {
				continue
			}
			for _, match := range bareMatches {
				provider, _, _ := parseDeepSeekModelTuple(match.Value)
				if strings.EqualFold(provider, pref) {
					return match.Value, nil
				}
			}
		}
		return bareMatches[0].Value, nil
	}
	for _, opt := range session.ModelOptions {
		if opt.Name != "" && strings.EqualFold(opt.Name, requestedModel) {
			return opt.Value, nil
		}
	}
	if strictExist || len(session.ModelOptions) > 0 {
		available := make([]string, 0, len(session.ModelOptions))
		for _, opt := range session.ModelOptions {
			if name := deepSeekReadableModelName(opt); name != "" {
				available = append(available, name)
			}
		}
		return "", agentproto.ErrorInfo{
			Severity:  agentproto.ErrorSeverityError,
			Code:      agentproto.ErrCodeDeepSeekModelUnavailable,
			Message:   fmt.Sprintf("DeepSeek Harness model %q is not available for the active profile (available: %s)", requestedModel, strings.Join(available, ", ")),
			Retryable: false,
		}.Normalize()
	}
	return requestedModel, nil
}

func containsEffortOption(options []reasoningEffortOption, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return false
	}
	for _, opt := range options {
		if strings.EqualFold(strings.TrimSpace(opt.Value), want) {
			return true
		}
	}
	return false
}

func isEffortConfigID(id, sessionEffortConfigID string) bool {
	return (sessionEffortConfigID != "" && strings.EqualFold(id, sessionEffortConfigID)) ||
		strings.EqualFold(id, "reasoning_effort") ||
		strings.EqualFold(id, "thought_level") ||
		strings.EqualFold(id, "thinking_level") ||
		strings.EqualFold(id, "effort")
}

func (t *Translator) buildDeepSeekPromptConfigSequence(session sessionState, command agentproto.Command) ([]configOptionSet, error) {
	sequence := make([]configOptionSet, 0, 2)
	modelCfgID := xutil.FirstNonEmpty(session.ModelConfigID, "model")
	effortCfgID := xutil.FirstNonEmpty(session.EffortConfigID, "reasoning_effort")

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

	preferredProvider := strings.TrimSpace(t.initialProvider)
	if !fromInitialModel {
		if curProvider, _, ok := parseDeepSeekModelTuple(session.CurrentModel); ok && curProvider != "" {
			preferredProvider = curProvider
		}
	}
	resolvedModel, err := resolveDeepSeekModelValue(session, explicitModel, preferredProvider, fromInitialModel)
	if err != nil {
		return nil, err
	}
	modelChanging := resolvedModel != "" && !strings.EqualFold(resolvedModel, strings.TrimSpace(session.CurrentModel))
	if modelChanging {
		sequence = append(sequence, configOptionSet{
			ID:          modelCfgID,
			Value:       resolvedModel,
			FromInitial: fromInitialModel,
		})
	}
	if explicitEffort != "" {
		normalizedEffort := normalizeACPReasoningEffort(DialectDeepSeek, explicitEffort)
		if normalizedEffort == "" {
			return nil, fmt.Errorf("unsupported DeepSeek reasoning effort %q", explicitEffort)
		}
		if !modelChanging && (session.EffortConfigID == "" || len(session.EffortOptions) == 0) {
			// Active DeepSeek model does not expose a reasoning_effort configOption.
		} else if !modelChanging && len(session.EffortOptions) > 0 && !containsEffortOption(session.EffortOptions, normalizedEffort) {
			if !fromInitialEffort {
				return nil, fmt.Errorf("reasoning effort %q is not supported by the active DeepSeek model", normalizedEffort)
			}
		} else if modelChanging || !strings.EqualFold(normalizedEffort, strings.TrimSpace(session.CurrentEffort)) {
			sequence = append(sequence, configOptionSet{
				ID:          effortCfgID,
				Value:       normalizedEffort,
				FromInitial: fromInitialEffort,
			})
		}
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

func (t *Translator) shouldSkipNextConfigStep(sessionID string, nextSet configOptionSet) bool {
	session := t.sessions[sessionID]
	if !isEffortConfigID(nextSet.ID, session.EffortConfigID) {
		return false
	}
	if t.isDeepSeek() {
		if session.EffortConfigID == "" || len(session.EffortOptions) == 0 {
			return true
		}
		if nextSet.FromInitial && !containsEffortOption(session.EffortOptions, nextSet.Value) {
			return true
		}
		return false
	}
	if t.isAntigravity() && nextSet.FromInitial {
		return session.EffortConfigID == "" || len(session.EffortOptions) == 0 || !containsEffortOption(session.EffortOptions, nextSet.Value)
	}
	return false
}

func effectiveToolKind(update, metadata map[string]any) (kind, mcpServer, mcpTool string) {
	rawKind := normalizeToolKind(xutil.LookupStringFromAny(update["kind"]))
	if rawKind == "" && metadata != nil {
		rawKind = normalizeToolKind(xutil.MetadataString(metadata, "kind"))
	}
	if rawKind != "" && rawKind != "other" {
		return rawKind, "", ""
	}
	title := strings.TrimSpace(xutil.FirstNonEmpty(
		xutil.LookupStringFromAny(update["title"]),
		xutil.MetadataString(metadata, "title"),
		xutil.LookupStringFromAny(update["name"]),
	))
	if title == "" {
		return rawKind, "", ""
	}
	if strings.HasPrefix(title, "mcp__") {
		rest := strings.TrimPrefix(title, "mcp__")
		if sep := strings.Index(rest, "__"); sep > 0 && sep+2 < len(rest) {
			return "mcp", rest[:sep], rest[sep+2:]
		}
		return "mcp", "", title
	}
	switch normalizeToolKind(title) {
	case "bash", "shell", "terminal", "execute", "run_command", "pwsh", "powershell":
		return "bash", "", ""
	case "edit", "write", "apply_patch", "patch", "write_file", "edit_file", "str_replace":
		return "edit", "", ""
	case "read", "read_file", "view_file":
		return "read", "", ""
	case "grep", "search", "ripgrep":
		return "grep", "", ""
	case "glob", "find_files":
		return "glob", "", ""
	case "list", "ls", "list_files":
		return "list", "", ""
	case "web_fetch", "fetch":
		return "web_fetch", "", ""
	case "web_search", "websearch":
		return "web_search", "", ""
	case "todo_write", "todowrite", "todo":
		return "todo_write", "", ""
	case "task", "subagent", "subagent_fork":
		return "task", "", ""
	default:
		return rawKind, "", ""
	}
}

func (t *Translator) mergeDeepSeekOpenSessions(threads []agentproto.ThreadSnapshotRecord, seen map[string]struct{}) []agentproto.ThreadSnapshotRecord {
	if !t.isDeepSeek() || len(t.openSessions) == 0 {
		return threads
	}
	openIDs := make([]string, 0, len(t.openSessions))
	for sessionID, open := range t.openSessions {
		if !open {
			continue
		}
		if _, exists := seen[sessionID]; exists {
			continue
		}
		openIDs = append(openIDs, sessionID)
	}
	sort.Slice(openIDs, func(i, j int) bool {
		if openIDs[i] == t.currentSessionID && openIDs[j] != t.currentSessionID {
			return true
		}
		if openIDs[j] == t.currentSessionID && openIDs[i] != t.currentSessionID {
			return false
		}
		return openIDs[i] < openIDs[j]
	})
	openThreads := make([]agentproto.ThreadSnapshotRecord, 0, len(openIDs))
	for _, sessionID := range openIDs {
		session, ok := t.sessions[sessionID]
		if !ok {
			session = sessionState{ID: sessionID, CWD: t.workspaceRoot}
		}
		if !t.filterSessionListCWDAllowed(session.CWD) {
			continue
		}
		seen[sessionID] = struct{}{}
		openThreads = append(openThreads, agentproto.ThreadSnapshotRecord{
			ThreadID: sessionID,
			Name:     session.Title,
			CWD:      session.CWD,
			Loaded:   sessionID == t.currentSessionID,
		})
	}
	merged := append(openThreads, threads...)
	for i := range merged {
		merged[i].ListOrder = i + 1
	}
	return merged
}

func (t *Translator) translateUnsupportedThreadHistoryRead(command agentproto.Command) Result {
	sessionID := strings.TrimSpace(command.Target.ThreadID)
	session := t.sessions[sessionID]
	cwd := t.canonicalCWD(session.CWD, command.Target.CWD, t.workspaceRoot)
	return Result{
		Events: []agentproto.Event{{
			Kind:      agentproto.EventThreadHistoryRead,
			CommandID: command.CommandID,
			ThreadID:  sessionID,
			ThreadHistory: &agentproto.ThreadHistoryRecord{
				Thread: agentproto.ThreadSnapshotRecord{
					ThreadID: sessionID,
					CWD:      cwd,
					Name:     session.Title,
					Loaded:   sessionID == t.currentSessionID,
				},
				Turns: nil,
			},
		}},
	}
}

func deepseekPermissionFallbackOptionID(options []permissionOption, approve bool) string {
	if approve {
		// Prefer one operation, but use a real session-wide grant when it is
		// the only advertised allow choice. Never invent an option id.
		for _, grant := range []string{"once", "always"} {
			for _, option := range options {
				if permissionApprovalGrant(option.ID, options) == grant {
					return option.ID
				}
			}
		}
		if len(options) == 0 {
			return "once"
		}
		return ""
	}
	for _, option := range options {
		kind, id := strings.ToLower(strings.TrimSpace(option.Kind)), strings.ToLower(strings.TrimSpace(option.ID))
		if strings.Contains(kind, "reject") || strings.Contains(kind, "deny") || (kind == "" && (strings.Contains(id, "reject") || strings.Contains(id, "deny"))) {
			return option.ID
		}
	}
	if len(options) == 0 {
		return "reject"
	}
	return ""
}

func (t *Translator) cancelPendingPermissionsForSession(sessionID string) [][]byte {
	sessionID = strings.TrimSpace(sessionID)
	if t == nil || len(t.pendingPermissions) == 0 || sessionID == "" {
		return nil
	}
	ids := make([]string, 0)
	for reqID, pending := range t.pendingPermissions {
		if strings.TrimSpace(pending.ThreadID) == sessionID {
			ids = append(ids, reqID)
		}
	}
	sort.Strings(ids)
	var frames [][]byte
	for _, reqID := range ids {
		pending := t.pendingPermissions[reqID]
		delete(t.pendingPermissions, reqID)
		if pending.NativeID == nil {
			continue
		}
		frame, err := marshalLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      pending.NativeID,
			"result": map[string]any{
				"outcome": map[string]any{
					"outcome": "cancelled",
				},
			},
		})
		if err == nil {
			frames = append(frames, frame)
		}
	}
	return frames
}

func (t *Translator) applyConfigOptionsListUpdate(sessionID string, rawList []map[string]any) []agentproto.Event {
	updated := t.upsertSession(sessionID, "", map[string]any{"configOptions": rawList})
	var events []agentproto.Event
	if settingsEvent, ok := threadSettingsEventForCurrentModel(sessionID, updated); ok {
		events = append(events, settingsEvent)
	}
	if modeEvent, ok := threadSettingsEventForCurrentMode(sessionID, updated); ok {
		events = append(events, modeEvent)
	}
	if (t.cachesModelCatalog() && len(updated.ModelOptions) > 0) || len(acpReasoningEffortCatalogOptions(t.dialect, updated.EffortOptions)) > 0 {
		if catalogEvent, ok := modelCatalogEventForConfigOptions(t.dialect, updated, ""); ok {
			t.cacheModelCatalogEvent(catalogEvent)
			events = append(events, catalogEvent)
		}
	}
	return events
}
