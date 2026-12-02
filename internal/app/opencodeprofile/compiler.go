package opencodeprofile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/modelcard"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
)

type CompileInput struct {
	Profile           config.OpenCodeProfile
	WorkspaceRoot     string
	RuntimeDir        string
	BaseEnv           []string
	RuntimeAccessMode string
}

type LaunchMaterial struct {
	Args            []string
	Env             []string
	AdmissionRef    *state.OpenCodeAdmissionRef
	RedactedSummary string
}

type configOverlay struct {
	Provider     map[string]providerOverlay `json:"provider,omitempty"`
	Model        string                     `json:"model,omitempty"`
	SmallModel   string                     `json:"small_model,omitempty"`
	Agent        map[string]agentOverlay    `json:"agent,omitempty"`
	Instructions string                     `json:"instructions,omitempty"`
	Permission   map[string]string          `json:"permission,omitempty"`
}

type providerOverlay struct {
	Name    string                  `json:"name,omitempty"`
	ID      string                  `json:"id,omitempty"`
	Env     []string                `json:"env,omitempty"`
	NPM     string                  `json:"npm,omitempty"`
	Models  map[string]modelOverlay `json:"models,omitempty"`
	Options map[string]any          `json:"options,omitempty"`
}

type modelOverlay struct {
	ID          string                    `json:"id,omitempty"`
	Name        string                    `json:"name,omitempty"`
	Attachment  bool                      `json:"attachment"`
	Reasoning   bool                      `json:"reasoning"`
	Temperature bool                      `json:"temperature"`
	ToolCall    bool                      `json:"tool_call"`
	ReleaseDate string                    `json:"release_date,omitempty"`
	Limit       map[string]int            `json:"limit,omitempty"`
	Cost        map[string]float64        `json:"cost,omitempty"`
	Variants    map[string]map[string]any `json:"variants,omitempty"`
	Options     map[string]any            `json:"options,omitempty"`
}

type agentOverlay struct {
	Description string            `json:"description,omitempty"`
	Mode        string            `json:"mode,omitempty"`
	Model       string            `json:"model,omitempty"`
	Prompt      string            `json:"prompt,omitempty"`
	Tools       map[string]bool   `json:"tools,omitempty"`
	Permission  map[string]string `json:"permission,omitempty"`
}

type authOverlay map[string]authProviderOverlay

type authProviderOverlay struct {
	Type string `json:"type"`
	Key  string `json:"key"`
}

func CompileLaunchMaterial(input CompileInput) (LaunchMaterial, error) {
	profile := input.Profile
	profile.ID = config.NormalizeOpenCodeProfileID(profile.ID)
	if profile.Revision == 0 {
		profile.Revision = 1
	}
	workspaceRoot := pathcanon.Native(input.WorkspaceRoot)
	args := []string{"acp"}
	if workspaceRoot != "" {
		args = append(args, "--cwd", workspaceRoot)
	}
	env := removeOpenCodeOverlayEnv(input.BaseEnv)
	material := LaunchMaterial{
		Args: args,
		Env:  env,
		AdmissionRef: &state.OpenCodeAdmissionRef{
			ProfileRef: state.OpenCodeProfileRef{
				ID:       profile.ID,
				Revision: profile.Revision,
			},
		},
	}
	if profile.BuiltIn || profile.ID == config.OpenCodeDefaultProfileID {
		overlay := configOverlay{
			Model:      systemOpenCodeRecentModelForACP(env),
			Agent:      openCodeAgentOverrides("", "", ""),
			Permission: openCodePermissionMode(input.RuntimeAccessMode),
		}
		if overlay.Model != "" || len(overlay.Agent) > 0 || len(overlay.Permission) > 0 {
			configRaw, err := json.Marshal(overlay)
			if err != nil {
				return LaunchMaterial{}, err
			}
			material.Env = config.UpsertEnvValue(material.Env, config.OpenCodeConfigContentEnv, string(configRaw))
			material.RedactedSummary = "opencode profile op_default inherit"
			if overlay.Model != "" {
				material.RedactedSummary += " model=" + overlay.Model
			}
			if accessMode := state.NormalizeOpenCodeRuntimeAccessMode(input.RuntimeAccessMode); accessMode != "" {
				material.RedactedSummary += " access=" + accessMode
			}
			return material, nil
		}
		material.RedactedSummary = "opencode profile op_default inherit"
		return material, nil
	}
	if status := config.OpenCodeAPIProfileStatus(profile.OpenCodeAPIProfileSecretConfig); status != "" {
		return LaunchMaterial{}, fmt.Errorf("%s", status)
	}
	if strings.EqualFold(strings.TrimSpace(profile.SourceKind), config.OpenCodeSourceKindNative) {
		model := strings.TrimSpace(profile.Model)
		if model == "" {
			model = systemOpenCodeRecentModelForACP(env)
		}
		overlay := configOverlay{
			Model:        model,
			SmallModel:   strings.TrimSpace(profile.SmallModel),
			Agent:        openCodeAgentOverrides("", profile.ReviewModel, profile.SubagentModel),
			Instructions: "",
			Permission:   openCodePermissionMode(input.RuntimeAccessMode),
		}
		configRaw, err := json.Marshal(overlay)
		if err != nil {
			return LaunchMaterial{}, err
		}
		env = config.UpsertEnvValue(env, config.OpenCodeConfigContentEnv, string(configRaw))
		if profile.ProjectConfigMode == config.OpenCodeProjectConfigDisable {
			env = config.UpsertEnvValue(env, config.OpenCodeDisableProjectConfigEnv, "1")
		}
		if effort := strings.ToLower(strings.TrimSpace(profile.ReasoningEffort)); effort != "" {
			env = config.UpsertEnvValue(env, config.OpenCodeEffortEnv, effort)
		}
		material.Env = env
		material.RedactedSummary = "opencode profile " + profile.ID + " native"
		if model != "" {
			material.RedactedSummary += " model=" + model
		}
		return material, nil
	}
	providerID := generatedProviderID(profile.ID)
	providerNPM := openCodeProviderNPM(profile.ProviderType)
	if providerNPM == "" {
		return LaunchMaterial{}, fmt.Errorf("opencode profile providerType is invalid")
	}
	if strings.TrimSpace(profile.Model) == "" ||
		(profile.ProviderType == config.OpenCodeProviderTypeOpenAICompatibleChat && strings.TrimSpace(profile.BaseURL) == "") ||
		strings.TrimSpace(profile.APIKey) == "" {
		return LaunchMaterial{}, fmt.Errorf("opencode profile is incomplete or missing expanded credentials")
	}
	providerOptions := openCodeProviderOptions(profile.BaseURL)
	models := make(map[string]modelOverlay)
	visionSupported := profile.VisionSupported
	addModelOverlay(models, profile.Model, profile.ReasoningEffort, modelOverlayOptions{
		ContextWindow:   profile.ContextWindow,
		MaxOutputTokens: profile.MaxOutputTokens,
		VisionSupported: &visionSupported,
	})
	addModelOverlay(models, profile.SmallModel, "", modelOverlayOptions{})
	addModelOverlay(models, profile.ReviewModel, "", modelOverlayOptions{})
	addModelOverlay(models, profile.SubagentModel, "", modelOverlayOptions{})
	configRaw, err := json.Marshal(configOverlay{
		Provider: map[string]providerOverlay{
			providerID: {
				Name:    "Codex Remote " + profile.Name,
				ID:      providerID,
				Env:     []string{},
				NPM:     providerNPM,
				Models:  models,
				Options: providerOptions,
			},
		},
		Model:        providerID + "/" + strings.TrimSpace(profile.Model),
		SmallModel:   prefixedModel(providerID, profile.SmallModel),
		Agent:        openCodeAgentOverrides(providerID, profile.ReviewModel, profile.SubagentModel),
		Instructions: "",
		Permission:   openCodePermissionMode(input.RuntimeAccessMode),
	})
	if err != nil {
		return LaunchMaterial{}, err
	}
	authRaw, err := json.Marshal(authOverlay{
		providerID: {Type: "api", Key: profile.APIKey},
	})
	if err != nil {
		return LaunchMaterial{}, err
	}
	env = config.UpsertEnvValue(env, config.OpenCodeConfigContentEnv, string(configRaw))
	env = config.UpsertEnvValue(env, config.OpenCodeAuthContentEnv, string(authRaw))
	if profile.ProjectConfigMode == config.OpenCodeProjectConfigDisable {
		env = config.UpsertEnvValue(env, config.OpenCodeDisableProjectConfigEnv, "1")
	}
	if profile.DataIsolationMode == config.OpenCodeDataIsolationProcess {
		runtimeDir := strings.TrimSpace(input.RuntimeDir)
		if runtimeDir == "" {
			return LaunchMaterial{}, fmt.Errorf("opencode data isolation requires runtime dir")
		}
		env = config.UpsertEnvValue(env, "XDG_DATA_HOME", filepath.Join(runtimeDir, "data"))
		env = config.UpsertEnvValue(env, "XDG_STATE_HOME", filepath.Join(runtimeDir, "state"))
		env = config.UpsertEnvValue(env, "XDG_CACHE_HOME", filepath.Join(runtimeDir, "cache"))
	}
	if effort := strings.ToLower(strings.TrimSpace(profile.ReasoningEffort)); effort != "" {
		env = config.UpsertEnvValue(env, config.OpenCodeEffortEnv, effort)
	}
	material.Env = env
	material.RedactedSummary = "opencode profile " + profile.ID + " provider=" + providerID + " apiKey=<redacted>"
	return material, nil
}

func openCodeProviderNPM(providerType string) string {
	switch strings.ToLower(strings.TrimSpace(providerType)) {
	case "", config.OpenCodeProviderTypeOpenAICompatibleChat:
		return "@ai-sdk/openai-compatible"
	case config.OpenCodeProviderTypeGoogleGemini:
		return "@ai-sdk/google"
	default:
		return ""
	}
}

func openCodeProviderOptions(baseURL string) map[string]any {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return nil
	}
	return map[string]any{"baseURL": baseURL}
}

func removeOpenCodeOverlayEnv(env []string) []string {
	remove := map[string]struct{}{
		config.OpenCodeConfigContentEnv:        {},
		config.OpenCodeAuthContentEnv:          {},
		config.OpenCodeDisableProjectConfigEnv: {},
		config.OpenCodeEffortEnv:               {},
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, blocked := remove[key]; blocked {
				continue
			}
		}
		out = append(out, entry)
	}
	return out
}

func generatedProviderID(profileID string) string {
	profileID = config.NormalizeOpenCodeProfileID(profileID)
	if strings.HasPrefix(profileID, "op_") {
		return "codex_remote_opencode_" + profileID
	}
	sum := sha256.Sum256([]byte("opencode-profile-provider-v1\x00" + profileID))
	return "codex_remote_opencode_" + hex.EncodeToString(sum[:8])
}

type modelOverlayOptions struct {
	ContextWindow   int
	MaxOutputTokens int
	VisionSupported *bool
}

func addModelOverlay(models map[string]modelOverlay, model, reasoningEffort string, opts modelOverlayOptions) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	if _, exists := models[model]; exists {
		return
	}
	lookup := modelcard.DefaultLookup(model)
	card := lookup.Card
	matched := lookup.Matched
	attachment := matched && card.Vision
	if opts.VisionSupported != nil {
		attachment = *opts.VisionSupported
	}
	contextLimit := 100000
	outputLimit := 10000
	if matched {
		if card.ContextWindow > 0 {
			contextLimit = card.ContextWindow
		}
		if card.MaxOutputTokens > 0 {
			outputLimit = card.MaxOutputTokens
		}
	}
	if opts.ContextWindow > 0 {
		contextLimit = opts.ContextWindow
	}
	if opts.MaxOutputTokens > 0 {
		outputLimit = opts.MaxOutputTokens
	}
	var levels []string
	if matched && len(card.ReasoningEfforts) > 0 {
		levels = card.ReasoningEfforts
	}
	reasoningEnabled := strings.TrimSpace(reasoningEffort) != "" || (matched && card.Reasoning)
	var variants map[string]map[string]any
	if reasoningEnabled {
		variants = openCodeReasoningVariants(reasoningEffort, levels)
	}
	models[model] = modelOverlay{
		ID:          model,
		Name:        model,
		Attachment:  attachment,
		Reasoning:   reasoningEnabled,
		Temperature: false,
		ToolCall:    true,
		ReleaseDate: "2025-01-01",
		Limit:       map[string]int{"context": contextLimit, "output": outputLimit},
		Cost:        map[string]float64{"input": 0, "output": 0},
		Variants:    variants,
		Options:     map[string]any{},
	}
}

func prefixedModel(providerID, model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	if strings.TrimSpace(providerID) == "" {
		return model
	}
	return providerID + "/" + model
}

func openCodeAgentOverrides(providerID, reviewModel, subagentModel string) map[string]agentOverlay {
	agents := map[string]agentOverlay{
		"review": {
			Description: "Strict read-only code reviewer",
			Mode:        "primary",
			Model:       prefixedModel(providerID, reviewModel),
			Prompt:      "Review the supplied changes carefully. Report concrete findings with file and line references. Do not modify files or run shell commands.",
			Tools: map[string]bool{
				"*":     false,
				"bash":  false,
				"edit":  false,
				"glob":  true,
				"grep":  true,
				"read":  true,
				"write": false,
				"task":  false,
			},
			Permission: map[string]string{
				"*":    "deny",
				"glob": "allow",
				"grep": "allow",
				"read": "allow",
			},
		},
	}
	if model := prefixedModel(providerID, subagentModel); model != "" {
		agents["general"] = agentOverlay{Model: model}
		agents["explore"] = agentOverlay{Model: model}
	}
	return agents
}

func openCodePermissionMode(value string) map[string]string {
	switch state.NormalizeOpenCodeRuntimeAccessMode(value) {
	case agentproto.AccessModeConfirm:
		return map[string]string{"*": "ask"}
	case agentproto.AccessModeFullAccess:
		return map[string]string{"*": "allow"}
	default:
		return nil
	}
}

func openCodeReasoningVariants(value string, cardLevels []string) map[string]map[string]any {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" && len(cardLevels) == 0 {
		return nil
	}
	levels := cardLevels
	if len(levels) == 0 {
		levels = []string{"low", "medium", "high", "xhigh", "max"}
	}
	variants := make(map[string]map[string]any, len(levels)+1)
	for _, level := range levels {
		level = strings.ToLower(strings.TrimSpace(level))
		if level != "" {
			variants[level] = map[string]any{}
		}
	}
	if value != "" {
		variants[value] = map[string]any{}
	}
	if len(variants) == 0 {
		return nil
	}
	return variants
}
