package acp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/adapterkit"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	acpProtocolVersion = 1
	clientName         = "codex-remote-feishu"
)

type Result struct {
	Events                   []agentproto.Event
	OutboundToChild          [][]byte
	OutboundToParent         [][]byte
	ResolvedCommandResponses []ResolvedCommandResponse
	Suppress                 bool
}

type ResolvedCommandResponse struct {
	RequestID     string
	RejectMessage string
}

type Translator struct {
	adapterkit.TranslatorBase
	dialect             Dialect
	instanceID          string
	workspaceRoot       string
	probeCWD            string
	mcpServers          []MCPServer
	promptInjectionMode string
	appendSystemPrompt  string
	initialProvider     string
	initialModel        string
	initialEffort       string
	initialMode         string

	serverCaps           serverCapabilities
	initialModelApplied  map[string]bool
	initialEffortApplied map[string]bool
	lastModelCatalog     *agentproto.ModelCatalogSnapshot

	currentSessionID string
	openSessions     map[string]bool
	sessions         map[string]sessionState
	activeTurns      map[string]*turnState
	messageItems     map[string]*itemState
	threadUsage      map[string]*agentproto.ThreadTokenUsage

	pendingRPC         map[string]pendingRPC
	pendingPermissions map[string]pendingPermission
	writeApprovals     map[string]writeApproval
	historyHydrations  map[string]*historyHydrationState
	nextItemSeq        int
}

type sessionState struct {
	ID                      string
	CWD                     string
	Title                   string
	Purpose                 agentproto.PromptPurpose
	ModelConfigID           string
	EffortConfigID          string
	ModeConfigID            string
	ModelOptions            []modelOption
	AvailableCombinedModels []modelOption
	EffortOptions           []reasoningEffortOption
	ModelSupportedEfforts   map[string][]reasoningEffortOption
	CurrentModel            string
	CurrentCombinedModel    string
	CurrentMode             string
	ModeOptions             []string
	CurrentEffort           string
	ConfigOptions           []map[string]any
}

type modelOption struct {
	Value       string
	Name        string
	Description string
}

type reasoningEffortOption struct {
	Value string
	Name  string
}

type configOptionState struct {
	ModelConfigID  string
	EffortConfigID string
	ModeConfigID   string
	ModelOptions   []modelOption
	ModeOptions    []string
	EffortOptions  []reasoningEffortOption
	CurrentModel   string
	CurrentMode    string
	CurrentEffort  string
}

type pendingRPC struct {
	Kind           string
	RequestID      string
	Command        agentproto.Command
	SessionID      string
	Turn           *turnState
	IsSteer        bool
	Cancelled      bool
	ConfigSequence []configOptionSet
	ConfigIndex    int
}

type configOptionSet struct {
	ID          string
	Value       string
	FromInitial bool
}

type pendingPermission struct {
	NativeID any
	ThreadID string
	TurnID   string
	ItemID   string
	Options  []permissionOption
}

type permissionOption struct {
	ID    string
	Kind  string
	Label string
}

type writeApproval struct {
	Always    bool
	Remaining int
}

type turnState struct {
	CommandID             string
	Initiator             agentproto.Initiator
	Purpose               agentproto.PromptPurpose
	ThreadID              string
	TurnID                string
	StartedAt             time.Time
	Completed             bool
	HasObservableOutput   bool
	HasReasoningOutput    bool
	HasToolActivity       bool
	Traffic               agentproto.TrafficClass
	PendingPromptRequests map[string]bool
	SteerPromptRequests   map[string]bool
}

type itemState struct {
	ItemID    string
	Kind      string
	ThreadID  string
	TurnID    string
	Order     int
	IsTodo    bool
	Started   bool
	Completed bool
	Text      strings.Builder
	Metadata  map[string]any
}

type historyHydrationState struct {
	Prefix    string
	CommandID string
	ThreadID  string
	CWD       string
	Turns     []agentproto.ThreadHistoryTurnRecord
	current   int
	itemByKey map[string]historyItemRef
}

type historyItemRef struct {
	Turn int
	Item int
}

func NewTranslator(instanceID, workspaceRoot string) *Translator {
	return NewTranslatorWithOptions(instanceID, workspaceRoot, TranslatorOptions{
		Dialect: DialectOpenCode,
	})
}

func NewTranslatorWithOptions(instanceID, workspaceRoot string, opts TranslatorOptions) *Translator {
	translator := &Translator{
		dialect:              normalizeDialect(opts.Dialect),
		instanceID:           strings.TrimSpace(instanceID),
		workspaceRoot:        pathcanon.Native(workspaceRoot),
		probeCWD:             pathcanon.Native(opts.ProbeCWD),
		promptInjectionMode:  normalizeTranslatorPromptInjectionMode(opts.PromptInjectionMode),
		appendSystemPrompt:   strings.TrimSpace(opts.AppendSystemPrompt),
		initialProvider:      strings.TrimSpace(opts.InitialProvider),
		initialModel:         strings.TrimSpace(opts.InitialModel),
		initialEffort:        strings.TrimSpace(opts.InitialEffort),
		initialMode:          strings.TrimSpace(opts.InitialMode),
		initialModelApplied:  map[string]bool{},
		initialEffortApplied: map[string]bool{},
		openSessions:         map[string]bool{},
		sessions:             map[string]sessionState{},
		activeTurns:          map[string]*turnState{},
		messageItems:         map[string]*itemState{},
		threadUsage:          map[string]*agentproto.ThreadTokenUsage{},
		pendingRPC:           map[string]pendingRPC{},
		pendingPermissions:   map[string]pendingPermission{},
		writeApprovals:       map[string]writeApproval{},
		historyHydrations:    map[string]*historyHydrationState{},
	}
	translator.InitNextID(1)
	return translator
}

// SetInitialSelection configures default provider/model/reasoning-effort overrides
// compiled from a runtime profile when explicit env overrides were not supplied.
func (t *Translator) SetInitialSelection(provider, model, effort string) {
	if t == nil {
		return
	}
	if strings.TrimSpace(provider) != "" && strings.TrimSpace(t.initialProvider) == "" {
		t.initialProvider = strings.TrimSpace(provider)
	}
	if strings.TrimSpace(model) != "" && strings.TrimSpace(t.initialModel) == "" {
		t.initialModel = strings.TrimSpace(model)
	}
	if strings.TrimSpace(effort) != "" && strings.TrimSpace(t.initialEffort) == "" {
		t.initialEffort = strings.TrimSpace(effort)
	}
}

// ResetForChildRestart clears per-process ACP session and turn state when the
// underlying ACP child process restarts so subsequent commands re-open sessions.
func (t *Translator) ResetForChildRestart() {
	if t == nil {
		return
	}
	t.serverCaps = serverCapabilities{}
	t.lastModelCatalog = nil
	t.currentSessionID = ""
	t.openSessions = map[string]bool{}
	t.sessions = map[string]sessionState{}
	t.activeTurns = map[string]*turnState{}
	t.messageItems = map[string]*itemState{}
	t.pendingRPC = map[string]pendingRPC{}
	t.pendingPermissions = map[string]pendingPermission{}
	t.writeApprovals = map[string]writeApproval{}
	t.historyHydrations = map[string]*historyHydrationState{}
	t.initialModelApplied = map[string]bool{}
	t.initialEffortApplied = map[string]bool{}
}

func (t *Translator) BuildInitializeFrame() ([]byte, error) {
	requestID := t.NextRequest("initialize")
	t.pendingRPC[requestID] = pendingRPC{Kind: "initialize"}
	return marshalLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      requestID,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": acpProtocolVersion,
			"clientCapabilities": map[string]any{
				"_meta": map[string]any{
					"terminal-auth": true,
				},
			},
			"clientInfo": map[string]any{
				"name":    clientName,
				"version": "0.1.0",
			},
		},
	})
}

func (t *Translator) ObserveClient(_ []byte) (Result, error) {
	return Result{}, nil
}

func (t *Translator) ObserveServer(line []byte) (Result, error) {
	var frame map[string]any
	if err := json.Unmarshal(line, &frame); err != nil {
		return Result{}, err
	}
	result := Result{Suppress: true}
	if method := strings.TrimSpace(xutil.LookupStringFromAny(frame["method"])); method != "" {
		return t.observeMethodFrame(frame, method, result)
	}
	if _, ok := frame["id"]; ok {
		return t.observeResponseFrame(frame, result)
	}
	return result, nil
}

func (t *Translator) TranslateCommand(command agentproto.Command) (Result, error) {
	switch command.Kind {
	case agentproto.CommandPromptSend:
		return t.translatePromptSend(command)
	case agentproto.CommandTurnInterrupt:
		return t.translateTurnInterrupt(command)
	case agentproto.CommandRequestRespond:
		return t.translateRequestRespond(command)
	case agentproto.CommandThreadsRefresh:
		return t.translateThreadsRefresh(command)
	case agentproto.CommandThreadHistoryRead:
		return t.translateThreadHistoryRead(command)
	case agentproto.CommandModelList:
		return t.translateModelList(command)
	case agentproto.CommandTurnSteer:
		return t.translateTurnSteer(command)
	case agentproto.CommandThreadCompactStart:
		return t.translateThreadCompactStart(command)
	case agentproto.CommandSessionClose:
		return t.translateSessionClose(command)
	default:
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
}

func (t *Translator) upsertSession(sessionID, cwd string, payload map[string]any) sessionState {
	session := t.sessions[sessionID]
	session.ID = sessionID
	session.CWD = t.canonicalCWD(cwd, session.CWD, t.workspaceRoot)
	session.Title = xutil.FirstNonEmpty(xutil.LookupStringFromAny(payload["title"]), session.Title)
	if options := xutil.MapsFromAny(payload["configOptions"]); len(options) != 0 {
		session.ConfigOptions = options
	}
	session = t.parseSessionStateFromPayload(session, payload)
	t.sessions[sessionID] = session
	return session
}

func (t *Translator) newTurn(sessionID string, command agentproto.Command) *turnState {
	turnID := t.dialectPrefix() + "-turn-" + strconv.Itoa(t.NextID())
	initiator := commandInitiator(command)
	traffic := agentproto.TrafficClass("")
	if command.Target.InternalHelper {
		traffic = agentproto.TrafficClassInternalHelper
	}
	return &turnState{
		CommandID:             command.CommandID,
		Initiator:             initiator,
		Purpose:               command.Target.Purpose,
		ThreadID:              sessionID,
		TurnID:                turnID,
		StartedAt:             time.Now().UTC(),
		Traffic:               traffic,
		PendingPromptRequests: map[string]bool{},
		SteerPromptRequests:   map[string]bool{},
	}
}

func (t *Translator) ensureTurnForSession(sessionID string) *turnState {
	if sessionID == "" {
		return nil
	}
	if turn := t.activeTurns[sessionID]; turn != nil {
		return turn
	}
	turn := &turnState{
		Initiator:             agentproto.Initiator{Kind: agentproto.InitiatorUnknown},
		ThreadID:              sessionID,
		TurnID:                t.dialectPrefix() + "-observed-turn-" + strconv.Itoa(t.NextID()),
		StartedAt:             time.Now().UTC(),
		PendingPromptRequests: map[string]bool{},
		SteerPromptRequests:   map[string]bool{},
	}
	t.activeTurns[sessionID] = turn
	return turn
}

func (t *Translator) annotateTurnEvent(turn *turnState, event agentproto.Event) agentproto.Event {
	if turn == nil {
		return event
	}
	event.CommandID = xutil.FirstNonEmpty(event.CommandID, turn.CommandID)
	event.Initiator = turn.Initiator
	if turn.Traffic != "" {
		event.TrafficClass = turn.Traffic
	}
	return event
}

func (t *Translator) buildPromptContent(inputs []agentproto.Input) ([]map[string]any, error) {
	if len(inputs) == 0 {
		return []map[string]any{{"type": "text", "text": ""}}, nil
	}
	output := make([]map[string]any, 0, len(inputs))
	for _, input := range inputs {
		switch input.Type {
		case agentproto.InputText:
			output = append(output, map[string]any{"type": "text", "text": input.Text})
		case agentproto.InputLocalImage:
			image, err := buildImageContent(input)
			if err != nil {
				return nil, err
			}
			output = append(output, image)
		case agentproto.InputRemoteImage:
			return nil, agentproto.ErrorInfo{
				Code:      t.dialectErrorCode("remote_image_not_supported"),
				Layer:     "wrapper",
				Stage:     "translate_command",
				Operation: string(agentproto.CommandPromptSend),
				Message:   fmt.Sprintf("%s runtime 当前只支持文本与本地图片输入。", t.dialectLabel()),
			}
		default:
			return nil, agentproto.ErrorInfo{
				Code:      t.dialectErrorCode("prompt_input_not_supported"),
				Layer:     "wrapper",
				Stage:     "translate_command",
				Operation: string(agentproto.CommandPromptSend),
				Message:   fmt.Sprintf("%s runtime 当前只支持文本与本地图片输入。", t.dialectLabel()),
			}
		}
	}
	return output, nil
}

func buildImageContent(input agentproto.Input) (map[string]any, error) {
	path := strings.TrimSpace(input.Path)
	if path == "" {
		return nil, fmt.Errorf("local image input requires path")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	mimeType := strings.TrimSpace(input.MIMEType)
	if mimeType == "" {
		mimeType = mime.TypeByExtension(filepath.Ext(path))
	}
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	return map[string]any{
		"type":     "image",
		"mimeType": mimeType,
		"data":     base64.StdEncoding.EncodeToString(data),
	}, nil
}

func (t *Translator) commandCWD(command agentproto.Command) string {
	return t.canonicalCWD(command.Target.CWD, t.workspaceRoot)
}

func (t *Translator) sessionWorkspace(sessionID string) string {
	session := t.sessions[sessionID]
	return t.canonicalCWD(session.CWD, t.workspaceRoot)
}

func (t *Translator) canonicalCWD(values ...string) string {
	return pathcanon.Native(xutil.FirstNonEmpty(values...))
}

func resolveWorkspaceWritePath(workspaceRoot, target string) (string, string, error) {
	workspaceRoot = pathcanon.Native(workspaceRoot)
	target = pathcanon.Native(target)
	if workspaceRoot == "" {
		return "", "", fmt.Errorf("workspace root is required")
	}
	if target == "" {
		return "", "", fmt.Errorf("write path is required")
	}
	baseAbs, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return "", "", err
	}
	baseAbs = filepath.Clean(baseAbs)
	baseReal, err := filepath.EvalSymlinks(baseAbs)
	if err != nil {
		return "", "", err
	}
	baseReal = filepath.Clean(baseReal)
	if !filepath.IsAbs(target) {
		target = filepath.Join(baseAbs, target)
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", "", err
	}
	targetAbs = filepath.Clean(targetAbs)
	realExisting, err := resolveExistingWritePathComponent(targetAbs)
	if err != nil {
		return "", "", err
	}
	if !pathWithinWorkspaceRoot(baseReal, realExisting) {
		return "", "", fmt.Errorf("fs/write_text_file path is outside workspace")
	}
	relBase := baseAbs
	if !pathWithinWorkspaceRoot(relBase, targetAbs) {
		relBase = baseReal
	}
	rel, err := filepath.Rel(relBase, targetAbs)
	if err != nil {
		return "", "", err
	}
	if rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || filepath.IsAbs(rel) {
		return "", "", fmt.Errorf("fs/write_text_file path is outside workspace")
	}
	return targetAbs, filepath.ToSlash(rel), nil
}

func resolveExistingWritePathComponent(targetAbs string) (string, error) {
	current := filepath.Clean(targetAbs)
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		info, lstatErr := os.Lstat(current)
		if lstatErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("fs/write_text_file path is outside workspace")
			}
			return "", err
		}
		if !os.IsNotExist(lstatErr) {
			return "", lstatErr
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		current = parent
	}
}

func pathWithinWorkspaceRoot(rootPath, targetPath string) bool {
	return pathcanon.Containment(rootPath, targetPath)
}

func simpleTextDiff(path, oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	var builder strings.Builder
	builder.WriteString("--- ")
	builder.WriteString(path)
	builder.WriteByte('\n')
	builder.WriteString("+++ ")
	builder.WriteString(path)
	builder.WriteByte('\n')
	builder.WriteString("@@\n")
	for _, line := range strings.Split(strings.TrimSuffix(oldText, "\n"), "\n") {
		if line == "" && oldText == "" {
			continue
		}
		builder.WriteByte('-')
		builder.WriteString(line)
		builder.WriteByte('\n')
	}
	for _, line := range strings.Split(strings.TrimSuffix(newText, "\n"), "\n") {
		if line == "" && newText == "" {
			continue
		}
		builder.WriteByte('+')
		builder.WriteString(line)
		builder.WriteByte('\n')
	}
	return builder.String()
}

func commandInitiator(command agentproto.Command) agentproto.Initiator {
	if command.Target.InternalHelper {
		return agentproto.Initiator{Kind: agentproto.InitiatorInternalHelper}
	}
	surfaceID := xutil.FirstNonEmpty(command.Origin.Surface, command.Origin.ChatID)
	if surfaceID == "" {
		return agentproto.Initiator{Kind: agentproto.InitiatorUnknown}
	}
	return agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface, SurfaceSessionID: surfaceID}
}

func marshalLine(payload map[string]any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func idKey(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return typed.String()
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	default:
		return xutil.Stringify(typed)
	}
}

func statusFromStopReason(reason string) string {
	switch strings.TrimSpace(reason) {
	case "cancelled":
		return "cancelled"
	case "max_tokens", "refusal":
		return "failed"
	default:
		return "completed"
	}
}

func unknownStopReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "end_turn", "max_tokens", "max_turn_requests", "refusal", "cancelled":
		return false
	default:
		return true
	}
}

func promptUsage(value any) (agentproto.TokenUsageBreakdown, bool) {
	raw, _ := value.(map[string]any)
	if raw == nil {
		return agentproto.TokenUsageBreakdown{}, false
	}
	usage := agentproto.TokenUsageBreakdown{
		InputTokens:           xutil.LookupIntFromAny(raw["inputTokens"]),
		CachedInputTokens:     xutil.LookupIntFromAny(raw["cachedReadTokens"]),
		OutputTokens:          xutil.LookupIntFromAny(raw["outputTokens"]),
		ReasoningOutputTokens: xutil.LookupIntFromAny(raw["thoughtTokens"]),
		TotalTokens:           xutil.LookupIntFromAny(raw["totalTokens"]),
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	return usage, usage.InputTokens != 0 || usage.OutputTokens != 0 || usage.TotalTokens != 0 || usage.CachedInputTokens != 0 || usage.ReasoningOutputTokens != 0
}

func parseConfigOptionsForDialect(dialect Dialect, options []map[string]any) configOptionState {
	var state configOptionState
	for _, option := range options {
		rawID := strings.TrimSpace(xutil.LookupStringFromAny(option["id"]))
		switch configOptionKind(option) {
		case "model":
			state.ModelConfigID = xutil.FirstNonEmpty(rawID, "model")
			state.CurrentModel = xutil.LookupStringFromAny(option["currentValue"])
			state.ModelOptions = parseModelOptionsForDialect(dialect, option["options"])
		case "mode":
			state.ModeConfigID = xutil.FirstNonEmpty(rawID, "mode")
			state.CurrentMode = xutil.LookupStringFromAny(option["currentValue"])
			state.ModeOptions = parseConfigOptionValues(option["options"])
		case "thought_level":
			state.EffortConfigID = xutil.FirstNonEmpty(rawID, "effort")
			state.CurrentEffort = normalizeACPReasoningEffort(dialect, xutil.LookupStringFromAny(option["currentValue"]))
			state.EffortOptions = parseReasoningEffortOptionsForDialect(dialect, option["options"])
		}
	}
	return state
}

func parseConfigOptionValues(value any) []string {
	var out []string
	for _, item := range flattenOptionItems(value) {
		if option := strings.TrimSpace(xutil.LookupStringFromAny(item["value"])); option != "" {
			out = append(out, option)
		}
	}
	return out
}

func parseModelOptions(value any) []modelOption {
	items := flattenOptionItems(value)
	out := make([]modelOption, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		option := modelOption{
			Value:       strings.TrimSpace(xutil.LookupStringFromAny(item["value"])),
			Name:        strings.TrimSpace(xutil.LookupStringFromAny(item["name"])),
			Description: strings.TrimSpace(xutil.LookupStringFromAny(item["description"])),
		}
		if option.Value == "" {
			continue
		}
		if _, dup := seen[option.Value]; dup {
			continue
		}
		seen[option.Value] = struct{}{}
		out = append(out, option)
	}
	return out
}

func parseReasoningEffortOptionsForDialect(dialect Dialect, value any) []reasoningEffortOption {
	var out []reasoningEffortOption
	for _, item := range flattenOptionItems(value) {
		option := reasoningEffortOption{
			Value: normalizeACPReasoningEffort(dialect, xutil.LookupStringFromAny(item["value"])),
			Name:  xutil.LookupStringFromAny(item["name"]),
		}
		if option.Value != "" {
			out = append(out, option)
		}
	}
	return out
}

func normalizeOpenCodeReasoningEffort(value string) string {
	return normalizeACPReasoningEffort(DialectOpenCode, value)
}

func normalizeACPReasoningEffort(dialect Dialect, value string) string {
	effort := strings.ToLower(strings.TrimSpace(value))
	switch effort {
	case "off":
		if normalizeDialect(dialect) == DialectDeepSeek {
			return effort
		}
		return ""
	case "minimal":
		if normalizeDialect(dialect) == DialectAntigravity {
			return effort
		}
		return ""
	case "low", "medium", "high", "xhigh", "max":
		return effort
	default:
		return ""
	}
}

func flattenOptionItems(value any) []map[string]any {
	items := xutil.MapsFromAny(value)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if _, ok := item["value"]; ok {
			out = append(out, item)
			continue
		}
		out = append(out, flattenOptionItems(item["options"])...)
	}
	return out
}

func parsePermissionOptions(value any) []permissionOption {
	rawOptions, _ := value.([]any)
	out := make([]permissionOption, 0, len(rawOptions))
	for _, raw := range rawOptions {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		option := permissionOption{
			ID:    xutil.LookupStringFromAny(item["optionId"]),
			Kind:  xutil.LookupStringFromAny(item["kind"]),
			Label: xutil.LookupStringFromAny(item["name"]),
		}
		if option.ID != "" {
			out = append(out, option)
		}
	}
	return out
}

func sanitizeID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	var builder strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			builder.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			builder.WriteRune(r)
		case r >= '0' && r <= '9':
			builder.WriteRune(r)
		case r == '-', r == '_', r == '.':
			builder.WriteRune(r)
		default:
			builder.WriteByte('_')
		}
	}
	return builder.String()
}
