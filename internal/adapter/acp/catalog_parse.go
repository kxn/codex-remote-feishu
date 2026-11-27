package acp

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

// AntigravityBaseACPArgs returns the canonical base CLI arguments required when
// launching `agy` in ACP server mode.
func AntigravityBaseACPArgs() []string {
	return []string{"acp", "--process-per-session", "--disable-telemetry"}
}

// AntigravityModelCatalogEntry describes a discovered Antigravity model and
// its supported reasoning efforts.
type AntigravityModelCatalogEntry struct {
	ID          string
	Name        string
	Description string
	Efforts     []string
}

// AntigravitySessionCatalog holds the canonical parsed model, effort, and mode
// metadata extracted from an Antigravity ACP `session/new` response payload.
type AntigravitySessionCatalog struct {
	Models         []AntigravityModelCatalogEntry
	DefaultModel   string
	DefaultEffort  string
	SupportedModes []string
	DefaultMode    string
}

// ParseAntigravitySessionCatalog parses an Antigravity ACP `session/new`
// payload into the canonical model catalog shared by ACP translation and
// admin model discovery.
func ParseAntigravitySessionCatalog(payload map[string]any) AntigravitySessionCatalog {
	catalog := AntigravitySessionCatalog{
		Models: []AntigravityModelCatalogEntry{},
	}
	if payload == nil {
		return catalog
	}

	session := (&Translator{dialect: DialectAntigravity}).parseSessionStateFromPayload(sessionState{}, payload)
	catalog.DefaultModel = strings.TrimSpace(xutil.FirstNonEmpty(session.CurrentCombinedModel, session.CurrentModel))
	catalog.DefaultEffort = strings.TrimSpace(session.CurrentEffort)
	catalog.DefaultMode = strings.TrimSpace(session.CurrentMode)
	catalog.SupportedModes = append([]string(nil), session.ModeOptions...)

	activeEfforts := make([]string, 0, len(session.EffortOptions))
	seenEffort := make(map[string]struct{}, len(session.EffortOptions))
	for _, opt := range session.EffortOptions {
		val := strings.TrimSpace(opt.Value)
		if val == "" {
			continue
		}
		key := strings.ToLower(val)
		if _, dup := seenEffort[key]; dup {
			continue
		}
		seenEffort[key] = struct{}{}
		activeEfforts = append(activeEfforts, val)
	}

	activeBase := strings.TrimSpace(session.CurrentModel)
	if len(session.AvailableCombinedModels) == 0 {
		for _, base := range session.ModelOptions {
			entry := AntigravityModelCatalogEntry{
				ID:          strings.TrimSpace(base.Value),
				Name:        strings.TrimSpace(base.Name),
				Description: strings.TrimSpace(base.Description),
			}
			if len(activeEfforts) > 0 && strings.EqualFold(entry.ID, activeBase) {
				entry.Efforts = append([]string(nil), activeEfforts...)
			}
			catalog.Models = append(catalog.Models, entry)
		}
		return catalog
	}

	for _, item := range session.AvailableCombinedModels {
		entry := AntigravityModelCatalogEntry{
			ID:          strings.TrimSpace(item.Value),
			Name:        strings.TrimSpace(item.Name),
			Description: strings.TrimSpace(item.Description),
		}
		if _, suffix := splitCombinedModelID(DialectAntigravity, entry.ID, session.ModelOptions); suffix != "" {
			entry.Efforts = []string{suffix}
		} else {
			canonical := xutil.FirstNonEmpty(canonicalModelOptionValue(entry.ID, session.ModelOptions), entry.ID)
			grouped := session.ModelSupportedEfforts[canonical]
			if len(grouped) > 0 {
				if len(activeEfforts) > 0 && strings.EqualFold(entry.ID, activeBase) {
					entry.Efforts = append([]string(nil), activeEfforts...)
				} else {
					entry.Efforts = make([]string, 0, len(grouped))
					for _, opt := range grouped {
						entry.Efforts = append(entry.Efforts, opt.Value)
					}
				}
			} else if len(activeEfforts) > 0 && strings.EqualFold(entry.ID, activeBase) {
				entry.Efforts = append([]string(nil), activeEfforts...)
			}
		}
		catalog.Models = append(catalog.Models, entry)
	}
	return catalog
}
