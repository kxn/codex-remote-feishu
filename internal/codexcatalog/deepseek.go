package codexcatalog

import (
	"embed"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/modelcard"
)

const (
	DeepSeekModelCatalogFileName = "deepseek-models-v1.json"
	MimoModelCatalogFileName     = "mimo-models-v1.json"
	managedModelCatalogDirName   = "codex-model-catalogs"
)

//go:embed deepseek_models.json mimo_models.json
var embeddedCatalogsFS embed.FS

func ManagedModelCatalogDir(stateDir string) string {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, managedModelCatalogDirName)
}

type ModelCatalogOverrides struct {
	ContextWindow   int
	VisionSupported *bool
	ReasoningEffort string
}

// HasEmbeddedSlug reports whether catalog's embedded JSON already contains an
// exact entry for model (trimmed, without proxy prefix stripping).
func HasEmbeddedSlug(catalog EmbeddedCatalog, model string) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	embeddedBySlug, _, err := parseEmbeddedCatalog(catalog)
	if err != nil {
		return false
	}
	_, ok := embeddedBySlug[model]
	return ok
}

// BuildEmbeddedModelCatalog 以指定内置目录为模板，生成只包含请求模型子集的
// 模型目录：已知 slug 复用内置条目，未知模型以该目录的 FallbackSlug 为模板
// 生成元数据（保证 codex 的 spawn_agent 能找到该模型）。
func BuildEmbeddedModelCatalog(catalog EmbeddedCatalog, models []string) []byte {
	return buildEmbeddedModelCatalog(catalog, models, nil)
}

// BuildEmbeddedModelCatalogWithOverrides builds an embedded model catalog subset
// enriched with Model Card defaults and optional primary-model overrides.
func BuildEmbeddedModelCatalogWithOverrides(catalog EmbeddedCatalog, models []string, overrides ModelCatalogOverrides) []byte {
	return buildEmbeddedModelCatalog(catalog, models, &overrides)
}

func parseEmbeddedCatalog(catalog EmbeddedCatalog) (map[string]map[string]json.RawMessage, map[string]json.RawMessage, error) {
	type catalogFile struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	var embedded catalogFile
	if err := json.Unmarshal(catalog.CatalogJSON(), &embedded); err != nil {
		return nil, nil, err
	}
	embeddedBySlug := make(map[string]map[string]json.RawMessage, len(embedded.Models))
	for _, entry := range embedded.Models {
		var slug string
		_ = json.Unmarshal(entry["slug"], &slug)
		embeddedBySlug[strings.TrimSpace(slug)] = entry
	}
	base, ok := embeddedBySlug[catalog.FallbackSlug]
	if !ok {
		return nil, nil, json.Unmarshal([]byte("invalid"), &embedded)
	}
	return embeddedBySlug, base, nil
}

func buildEmbeddedModelCatalog(catalog EmbeddedCatalog, models []string, overrides *ModelCatalogOverrides) []byte {
	seen := map[string]bool{}
	requested := make([]string, 0, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		requested = append(requested, model)
	}
	if len(requested) == 0 {
		return nil
	}

	embeddedBySlug, base, err := parseEmbeddedCatalog(catalog)
	if err != nil {
		return nil
	}
	modelsOut := make([]map[string]json.RawMessage, 0, len(requested))
	for idx, model := range requested {
		entry, isExact := embeddedBySlug[model]
		if isExact {
			entry = cloneRawEntry(entry)
		} else {
			entry = cloneRawEntry(base)
			entry["slug"], _ = json.Marshal(model)
			entry["display_name"], _ = json.Marshal(model)
			entry["description"], _ = json.Marshal("Model provided by Codex Remote profile.")
			entry["priority"], _ = json.Marshal(100)
		}
		if overrides != nil {
			applyModelCatalogOverrides(entry, model, isExact, idx == 0, *overrides)
		}
		modelsOut = append(modelsOut, entry)
	}
	raw, err := json.Marshal(struct {
		Models []map[string]json.RawMessage `json:"models"`
	}{Models: modelsOut})
	if err != nil {
		return nil
	}
	return raw
}

func applyModelCatalogOverrides(entry map[string]json.RawMessage, model string, isExact, isPrimary bool, overrides ModelCatalogOverrides) {
	lookup := modelcard.DefaultLookup(model)
	card := lookup.Card
	matched := lookup.Matched
	contextWindow := 0
	if !isExact && matched && card.ContextWindow > 0 {
		contextWindow = card.ContextWindow
	}
	if isPrimary && overrides.ContextWindow > 0 {
		contextWindow = overrides.ContextWindow
	}
	if contextWindow > 0 {
		entry["context_window"], _ = json.Marshal(contextWindow)
		entry["max_context_window"], _ = json.Marshal(contextWindow)
	}
	if isPrimary && overrides.VisionSupported != nil {
		modalities := []string{"text"}
		if *overrides.VisionSupported {
			modalities = []string{"text", "image"}
		}
		entry["input_modalities"], _ = json.Marshal(modalities)
	} else if !isExact && matched {
		modalities := []string{"text"}
		if card.Vision {
			modalities = []string{"text", "image"}
		}
		entry["input_modalities"], _ = json.Marshal(modalities)
	}
	if !isExact && matched && len(card.ReasoningEfforts) > 0 {
		type reasoningLevelEntry struct {
			Effort      string `json:"effort"`
			Description string `json:"description"`
		}
		levels := make([]reasoningLevelEntry, 0, len(card.ReasoningEfforts))
		for _, lvl := range card.ReasoningEfforts {
			levels = append(levels, reasoningLevelEntry{Effort: lvl, Description: lvl})
		}
		entry["supported_reasoning_levels"], _ = json.Marshal(levels)
		if card.DefaultReasoningEffort != "" {
			entry["default_reasoning_level"], _ = json.Marshal(card.DefaultReasoningEffort)
		}
	}
	if isPrimary && strings.TrimSpace(overrides.ReasoningEffort) != "" {
		entry["default_reasoning_level"], _ = json.Marshal(strings.TrimSpace(overrides.ReasoningEffort))
	}
}

func cloneRawEntry(entry map[string]json.RawMessage) map[string]json.RawMessage {
	cloned := make(map[string]json.RawMessage, len(entry))
	for key, value := range entry {
		cloned[key] = append([]byte(nil), value...)
	}
	return cloned
}
