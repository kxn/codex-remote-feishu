package deepseekprofile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type CompileOptions struct {
	HomeDir            string
	Profile            config.DeepSeekProfile
	AccessMode         string
	DenyEscalation     bool
	TeamMode           bool
	AppendSystemPrompt string
	SessionStorageRoot string
}

type LaunchMaterial struct {
	PatchYAML              string
	Env                    map[string]string
	InitialProvider        string
	InitialModel           string
	InitialReasoningEffort string
	VisionSupported        bool
	InheritedWebModels     bool
}

var providerOnlyPatchIDs = map[string]bool{
	"llm-deepseek":         true,
	"llm-deepseek-account": true,
	"llm-pi-ai":            true,
}

var whitelistedWebPatchIDs = map[string]bool{
	"llm-deepseek":         true,
	"llm-deepseek-account": true,
	"llm-pi-ai":            true,
	"agent-default-model":  true,
}

// SanitizePersonaSuffix neutralizes template delimiters like `{{foo}}` (even
// nested/repeated braces like `{{{foo}}}`) that `@deepseek-ai/dsh-system-prompt`
// rejects with `-32603` when unregistered.
func SanitizePersonaSuffix(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	for strings.Contains(text, "{{") {
		text = strings.ReplaceAll(text, "{{", "{ {")
	}
	return text
}

func CompileLaunchMaterial(opts CompileOptions) (LaunchMaterial, error) {
	homeDir := strings.TrimSpace(opts.HomeDir)
	effectiveAccess := state.NormalizeDeepSeekRuntimeAccessMode(opts.AccessMode)
	if opts.TeamMode {
		effectiveAccess = agentproto.AccessModeFullAccess
	}

	dshPermMode := "workspace-write"
	approvalPolicy := "ask"
	switch effectiveAccess {
	case agentproto.AccessModeFullAccess:
		dshPermMode = "danger-full-access"
		approvalPolicy = "never"
	case "plan":
		dshPermMode = "read-only"
		if opts.DenyEscalation {
			approvalPolicy = "never"
		}
	}

	env := map[string]string{
		"DSH_TELEMETRY_MODE":  "DISABLED",
		"DSH_PERMISSION_MODE": dshPermMode,
	}
	if homeDir != "" {
		env[config.DeepSeekHomeDirEnv] = filepath.Clean(homeDir)
	}

	var yamlBlocks []string
	appendJSONEntry := func(entry map[string]any) error {
		b, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		yamlBlocks = append(yamlBlocks, "- "+string(b))
		return nil
	}

	mat := LaunchMaterial{
		Env: env,
	}

	isDefault := opts.Profile.BuiltIn || config.IsBuiltInDeepSeekProfileID(opts.Profile.ID)
	prof := config.NormalizeDeepSeekProfileConfig(opts.Profile.DeepSeekProfileConfig)
	if isDefault || prof.SourceKind == config.DeepSeekSourceKindNative {
		acpHasProviderConfig := homeDir != "" && fileContainsProviderConfig(filepath.Join(homeDir, "profiles", "acp", "cordis.patch.yml"))
		if !acpHasProviderConfig && homeDir != "" {
			webPatchPath := filepath.Join(homeDir, "profiles", "web", "cordis.patch.yml")
			rawBlocks, _, defProvider, defModel, err := extractWhitelistedWebPatchBlocks(webPatchPath)
			if err == nil && len(rawBlocks) > 0 {
				yamlBlocks = append(yamlBlocks, rawBlocks...)
				mat.InheritedWebModels = true
				if defProvider != "" && defModel != "" {
					mat.InitialProvider = defProvider
					mat.InitialModel = defModel
					if err := appendJSONEntry(map[string]any{
						"id": "acp",
						"config": map[string]any{
							"provider": defProvider,
							"model":    defModel,
						},
					}); err != nil {
						return LaunchMaterial{}, err
					}
				}
			}
		}
		if !isDefault {
			if prof.Model != "" {
				mat.InitialModel = prof.Model
			}
			if prof.ReasoningEffort != "" {
				mat.InitialReasoningEffort = prof.ReasoningEffort
			}
			mat.VisionSupported = prof.VisionSupported
		}
	} else {
		if prof.APIKey != "" {
			env[config.DeepSeekProfileAPIKeyEnv] = prof.APIKey
		}
		mat.InitialReasoningEffort = prof.ReasoningEffort
		mat.VisionSupported = prof.VisionSupported

		switch prof.ProviderType {
		case config.DeepSeekProviderOpenAICompatible, config.DeepSeekProviderAnthropicCompatible:
			if prof.BaseURL == "" || prof.Model == "" {
				return LaunchMaterial{}, fmt.Errorf("deepseek profile %q requires baseURL and model", prof.Name)
			}
			apiKind := "openai-completions"
			if prof.ProviderType == config.DeepSeekProviderAnthropicCompatible {
				apiKind = "anthropic-messages"
			}
			models := buildPiAiModels(prof)
			providerCfg := map[string]any{
				"displayName": xutil.FirstNonEmpty(prof.Name, "Custom Provider"),
				"api":         apiKind,
				"baseURL":     prof.BaseURL,
				"models":      models,
			}
			if prof.APIKey != "" {
				providerCfg["apiKeyEnv"] = config.DeepSeekProfileAPIKeyEnv
			}
			if prof.ProviderType == config.DeepSeekProviderOpenAICompatible && prof.ThinkingFormat != "" {
				providerCfg["compat"] = map[string]any{
					"thinkingFormat": prof.ThinkingFormat,
				}
			}
			if err := appendJSONEntry(map[string]any{
				"id":   "llm-pi-ai",
				"name": "@deepseek-ai/dsh-llm-pi-ai",
				"config": map[string]any{
					"providers": map[string]any{
						"codex-remote-profile": providerCfg,
					},
				},
			}); err != nil {
				return LaunchMaterial{}, err
			}
			mat.InitialProvider = "codex-remote-profile"
			mat.InitialModel = prof.Model
			if err := appendJSONEntry(map[string]any{
				"id": "acp",
				"config": map[string]any{
					"provider": "codex-remote-profile",
					"model":    prof.Model,
				},
			}); err != nil {
				return LaunchMaterial{}, err
			}
		default:
			model := xutil.FirstNonEmpty(prof.Model, config.DeepSeekDefaultOfficialModel)
			llmCfg := map[string]any{}
			if prof.APIKey != "" {
				llmCfg["apiKeyEnv"] = config.DeepSeekProfileAPIKeyEnv
			}
			if prof.BaseURL != "" {
				llmCfg["baseURL"] = prof.BaseURL
			}
			if officialEffort := compileDeepSeekOfficialReasoningEffort(prof.ReasoningEffort); officialEffort != "" {
				llmCfg["reasoningEffort"] = officialEffort
			}
			if needsCustomDeepSeekOfficialModels(prof, model) {
				llmCfg["models"] = buildDeepSeekOfficialModels(prof, model)
			}
			if err := appendJSONEntry(map[string]any{
				"id":     "llm-deepseek",
				"name":   "@deepseek-ai/dsh-llm-deepseek-api-key",
				"config": llmCfg,
			}); err != nil {
				return LaunchMaterial{}, err
			}
			mat.InitialProvider = "deepseek-official"
			mat.InitialModel = model
			if err := appendJSONEntry(map[string]any{
				"id": "acp",
				"config": map[string]any{
					"provider": "deepseek-official",
					"model":    model,
				},
			}); err != nil {
				return LaunchMaterial{}, err
			}
		}
	}

	if err := appendJSONEntry(map[string]any{
		"id": "sandbox-policy",
		"config": map[string]any{
			"mode": dshPermMode,
		},
	}); err != nil {
		return LaunchMaterial{}, err
	}
	if err := appendJSONEntry(map[string]any{
		"id": "approval",
		"config": map[string]any{
			"policy": approvalPolicy,
		},
	}); err != nil {
		return LaunchMaterial{}, err
	}

	persona := joinNonEmpty("\n\n", SanitizePersonaSuffix(opts.Profile.Instruction), SanitizePersonaSuffix(opts.AppendSystemPrompt))
	if persona != "" {
		if err := appendJSONEntry(map[string]any{
			"id": "system-prompt",
			"config": map[string]any{
				"personaPrefix": "You are a coding agent powered by the {{model}} model.",
				"personaSuffix": persona,
			},
		}); err != nil {
			return LaunchMaterial{}, err
		}
	}

	if opts.TeamMode {
		for _, disabledID := range []string{"tool-agent-team", "tool-subagent-control"} {
			if err := appendJSONEntry(map[string]any{
				"id":       disabledID,
				"disabled": true,
			}); err != nil {
				return LaunchMaterial{}, err
			}
		}
	}
	if storageRoot := strings.TrimSpace(opts.SessionStorageRoot); storageRoot != "" {
		for _, entry := range []struct {
			id  string
			dir string
		}{
			{id: "session-persistence-jsonl", dir: filepath.Join(storageRoot, "sessions")},
			{id: "storage-json", dir: filepath.Join(storageRoot, "storages")},
		} {
			if err := appendJSONEntry(map[string]any{
				"id": entry.id,
				"config": map[string]any{
					"root": entry.dir,
				},
			}); err != nil {
				return LaunchMaterial{}, err
			}
		}
	}

	if len(yamlBlocks) > 0 {
		mat.PatchYAML = strings.Join(yamlBlocks, "\n") + "\n"
	}
	return mat, nil
}

func compileDeepSeekOfficialReasoningEffort(effort string) string {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "off", "low", "high", "max":
		return strings.ToLower(strings.TrimSpace(effort))
	case "xhigh":
		return "max"
	default:
		// dsh-llm-deepseek schema only accepts off|low|high|max; omit medium/empty.
		return ""
	}
}

func isBuiltInDeepSeekOfficialModel(model string) bool {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "deepseek-flash", "deepseek-v4-pro":
		return true
	default:
		return false
	}
}

func needsCustomDeepSeekOfficialModels(prof config.DeepSeekProfileConfig, resolvedModel string) bool {
	if len(prof.ExtraModels) > 0 || prof.ContextWindow > 0 || prof.MaxOutputTokens > 0 {
		return true
	}
	if prof.Model != "" && !isBuiltInDeepSeekOfficialModel(prof.Model) {
		return true
	}
	if prof.VisionSupported && !strings.EqualFold(strings.TrimSpace(resolvedModel), "deepseek-flash") {
		return true
	}
	return false
}

func buildPiAiModels(prof config.DeepSeekProfileConfig) []map[string]any {
	names := append([]string{prof.Model}, prof.ExtraModels...)
	input := []string{"text"}
	if prof.VisionSupported {
		input = []string{"text", "image"}
	}
	efforts := map[string]any{
		"off":    nil,
		"low":    "low",
		"medium": "medium",
		"high":   "high",
		"xhigh":  "xhigh",
		"max":    "max",
	}
	seen := map[string]struct{}{}
	out := make([]map[string]any, 0, len(names))
	for _, id := range names {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		entry := map[string]any{
			"id":               id,
			"name":             id,
			"input":            input,
			"reasoningEfforts": efforts,
		}
		if prof.ContextWindow > 0 {
			entry["contextWindow"] = prof.ContextWindow
		}
		if prof.MaxOutputTokens > 0 {
			entry["maxTokens"] = prof.MaxOutputTokens
		}
		out = append(out, entry)
	}
	return out
}

func buildDeepSeekOfficialModels(prof config.DeepSeekProfileConfig, primary string) []map[string]any {
	names := append([]string{primary}, prof.ExtraModels...)
	seen := map[string]struct{}{}
	out := make([]map[string]any, 0, len(names))
	for _, id := range names {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		entry := map[string]any{
			"id":   id,
			"name": id,
		}
		if prof.VisionSupported {
			entry["inputModalities"] = []string{"text", "image"}
		}
		if prof.ContextWindow > 0 {
			entry["contextWindow"] = prof.ContextWindow
		}
		if prof.MaxOutputTokens > 0 {
			entry["maxTokens"] = prof.MaxOutputTokens
		}
		out = append(out, entry)
	}
	return out
}

func fileContainsProviderConfig(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	blocks, hasProvider, _, _, err := extractWhitelistedBlocksFromContent(string(raw))
	return err == nil && len(blocks) > 0 && hasProvider
}

func extractWhitelistedWebPatchBlocks(path string) ([]string, bool, string, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, "", "", err
	}
	return extractWhitelistedBlocksFromContent(string(raw))
}

func extractWhitelistedBlocksFromContent(content string) ([]string, bool, string, string, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || trimmed == "[]" {
		return nil, false, "", "", nil
	}
	if strings.HasPrefix(trimmed, "[") {
		return extractWhitelistedJSONBlocks(trimmed)
	}
	return extractWhitelistedYAMLBlocks(content)
}

func extractWhitelistedJSONBlocks(raw string) ([]string, bool, string, string, error) {
	var items []map[string]any
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, false, "", "", err
	}
	var out []string
	var defProvider, defModel string
	hasProvider := false
	for _, item := range items {
		id := strings.TrimSpace(xutil.LookupStringFromAny(item["id"]))
		if !whitelistedWebPatchIDs[id] {
			continue
		}
		if providerOnlyPatchIDs[id] {
			hasProvider = true
		}
		if id == "agent-default-model" {
			if cfg, _ := item["config"].(map[string]any); cfg != nil {
				defProvider = strings.TrimSpace(xutil.LookupStringFromAny(cfg["provider"]))
				defModel = strings.TrimSpace(xutil.LookupStringFromAny(cfg["model"]))
			}
		}
		b, err := json.Marshal(item)
		if err != nil {
			continue
		}
		out = append(out, "- "+string(b))
	}
	return out, hasProvider, defProvider, defModel, nil
}

func extractWhitelistedYAMLBlocks(content string) ([]string, bool, string, string, error) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	type block struct {
		lines []string
	}
	var blocks []block
	var current *block
	for _, line := range lines {
		if strings.HasPrefix(line, "- ") || strings.TrimRight(line, " \t") == "-" {
			if current != nil {
				blocks = append(blocks, *current)
			}
			current = &block{lines: []string{line}}
			continue
		}
		if current == nil {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		current.lines = append(current.lines, line)
	}
	if current != nil {
		blocks = append(blocks, *current)
	}

	var out []string
	var defProvider, defModel string
	hasProvider := false
	for _, blk := range blocks {
		id, flowProvider, flowModel := parseTopLevelYAMLBlockMeta(blk.lines)
		if !whitelistedWebPatchIDs[id] {
			continue
		}
		if providerOnlyPatchIDs[id] {
			hasProvider = true
		}
		if id == "agent-default-model" {
			if flowProvider != "" || flowModel != "" {
				defProvider, defModel = flowProvider, flowModel
			} else {
				defProvider, defModel = parseYAMLDefaultModel(blk.lines)
			}
		}
		out = append(out, strings.TrimRight(strings.Join(blk.lines, "\n"), "\n"))
	}
	return out, hasProvider, defProvider, defModel, nil
}

func parseTopLevelYAMLBlockMeta(lines []string) (id, defProvider, defModel string) {
	if len(lines) == 0 {
		return "", "", ""
	}
	firstTrimmed := strings.TrimSpace(strings.TrimPrefix(lines[0], "-"))
	if strings.HasPrefix(firstTrimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(firstTrimmed), &obj); err == nil {
			id = strings.TrimSpace(xutil.LookupStringFromAny(obj["id"]))
			if cfg, _ := obj["config"].(map[string]any); cfg != nil {
				defProvider = strings.TrimSpace(xutil.LookupStringFromAny(cfg["provider"]))
				defModel = strings.TrimSpace(xutil.LookupStringFromAny(cfg["model"]))
			}
			return id, defProvider, defModel
		}
	}
	return parseTopLevelYAMLID(lines), "", ""
}

func parseTopLevelYAMLID(lines []string) string {
	itemIndent := -1
	for idx, line := range lines {
		if idx == 0 {
			afterDash := strings.TrimPrefix(line, "-")
			trimmed := strings.TrimSpace(afterDash)
			if strings.HasPrefix(trimmed, "id:") {
				return trimYAMLScalar(strings.TrimPrefix(trimmed, "id:"))
			}
			if trimmed != "" {
				// Indent of inline first key (after "- ")
				leadSpaces := len(line) - len(strings.TrimLeft(strings.TrimPrefix(line, "-"), " "))
				if leadSpaces >= 2 {
					itemIndent = leadSpaces
				} else {
					itemIndent = 2
				}
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent == 0 {
			break
		}
		if itemIndent < 0 {
			itemIndent = indent
		}
		if indent == itemIndent && strings.HasPrefix(trimmed, "id:") {
			return trimYAMLScalar(strings.TrimPrefix(trimmed, "id:"))
		}
	}
	return ""
}

func parseYAMLDefaultModel(lines []string) (string, string) {
	var provider, model string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "provider:"):
			provider = trimYAMLScalar(strings.TrimPrefix(trimmed, "provider:"))
		case strings.HasPrefix(trimmed, "model:"):
			model = trimYAMLScalar(strings.TrimPrefix(trimmed, "model:"))
		}
	}
	return provider, model
}

func stripYAMLInlineComment(val string) string {
	var quote byte
	escaped := false
	for i := 0; i < len(val); i++ {
		ch := val[i]
		if escaped {
			escaped = false
			continue
		}
		if quote == '"' && ch == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == '#' && (i == 0 || val[i-1] == ' ' || val[i-1] == '\t') {
			return strings.TrimSpace(val[:i])
		}
	}
	return strings.TrimSpace(val)
}

func trimYAMLScalar(val string) string {
	val = stripYAMLInlineComment(val)
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		return strings.TrimSpace(val[1 : len(val)-1])
	}
	return val
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return strings.Join(out, sep)
}
