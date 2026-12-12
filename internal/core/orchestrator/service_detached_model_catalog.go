package orchestrator

import (
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func detachedModelCatalogKey(backend agentproto.Backend, profileID string) string {
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendCodex:
		return "codex:" + state.NormalizeDesiredCodexProfileID(profileID)
	case agentproto.BackendAntigravity:
		return "antigravity"
	default:
		return ""
	}
}

func usableModelCatalogSnapshot(snapshot *agentproto.ModelCatalogSnapshot) bool {
	return snapshot != nil &&
		!snapshot.Unsupported &&
		strings.TrimSpace(snapshot.ErrorMessage) == "" &&
		len(snapshot.Entries) > 0
}

func (s *Service) codexProfileSupportsDetachedCatalog(profileID string) (string, bool) {
	normalizedID := state.NormalizeDesiredCodexProfileID(profileID)
	profile, ok := s.codexProfileSummaryByID(normalizedID)
	if !ok {
		return normalizedID, normalizedID == state.DefaultCodexProfileID
	}
	if _, fixed := fixedCodexAPIProfileModel(profile); fixed {
		return "", false
	}
	if profile.Kind != "" && profile.Kind != state.CodexProfileKindNative && profile.Kind != state.CodexProfileKindOAuth {
		return "", false
	}
	return normalizedID, true
}

func (s *Service) detachedModelCatalogTargetForSurface(surface *state.SurfaceConsoleRecord, backend agentproto.Backend) (agentproto.Backend, string, bool) {
	if s == nil || surface == nil || strings.TrimSpace(surface.AttachedInstanceID) != "" {
		return "", "", false
	}
	if isRemotePathPickerNode(s.surfaceTargetNodeID(surface)) {
		return "", "", false
	}
	backend = agentproto.NormalizeBackend(backend)
	switch backend {
	case agentproto.BackendCodex:
		profileID, ok := s.codexProfileSupportsDetachedCatalog(s.surfaceCodexProfileID(surface))
		if !ok {
			return "", "", false
		}
		return agentproto.BackendCodex, profileID, true
	case agentproto.BackendAntigravity:
		return agentproto.BackendAntigravity, "", true
	default:
		return "", "", false
	}
}

func (s *Service) DetachedModelCatalogTarget(surfaceID string) (agentproto.Backend, string, bool) {
	if s == nil || s.root == nil {
		return "", "", false
	}
	surface := s.root.Surfaces[strings.TrimSpace(surfaceID)]
	if surface == nil {
		return "", "", false
	}
	return s.detachedModelCatalogTargetForSurface(surface, s.surfaceBackend(surface))
}

func (s *Service) modelCatalogInstanceForSurface(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, backend agentproto.Backend) *state.InstanceRecord {
	if inst != nil {
		return inst
	}
	targetBackend, profileID, ok := s.detachedModelCatalogTargetForSurface(surface, backend)
	if !ok {
		return nil
	}
	if snap := s.detachedModelCatalogs[detachedModelCatalogKey(targetBackend, profileID)]; usableModelCatalogSnapshot(snap) {
		return &state.InstanceRecord{
			Backend:      targetBackend,
			ModelCatalog: snap,
		}
	}
	if s.root == nil || len(s.root.Instances) == 0 {
		return nil
	}
	instanceIDs := make([]string, 0, len(s.root.Instances))
	for id := range s.root.Instances {
		instanceIDs = append(instanceIDs, id)
	}
	sort.Strings(instanceIDs)
	for _, id := range instanceIDs {
		cand := s.root.Instances[id]
		if cand == nil || !cand.Online || !s.instanceMatchesSurfaceNode(surface, cand) || state.EffectiveInstanceBackend(cand) != targetBackend {
			continue
		}
		if targetBackend == agentproto.BackendCodex && state.NormalizeDesiredCodexProfileID(cand.CodexProfileID) != profileID {
			continue
		}
		if modelReasoningCatalogUnavailable(cand) || len(cand.ModelCatalog.Entries) == 0 {
			continue
		}
		return &state.InstanceRecord{
			Backend:      targetBackend,
			ModelCatalog: cand.ModelCatalog,
		}
	}
	return nil
}

func (s *Service) cacheDetachedModelCatalogFromInstance(inst *state.InstanceRecord) (agentproto.Backend, string, bool) {
	if s == nil || inst == nil || state.InstanceIsRemote(inst) || !usableModelCatalogSnapshot(inst.ModelCatalog) {
		return "", "", false
	}
	backend := state.EffectiveInstanceBackend(inst)
	profileID := ""
	switch backend {
	case agentproto.BackendCodex:
		var ok bool
		profileID, ok = s.codexProfileSupportsDetachedCatalog(inst.CodexProfileID)
		if !ok {
			return "", "", false
		}
	case agentproto.BackendAntigravity:
	default:
		return "", "", false
	}
	key := detachedModelCatalogKey(backend, profileID)
	if key == "" {
		return "", "", false
	}
	if s.detachedModelCatalogs == nil {
		s.detachedModelCatalogs = map[string]*agentproto.ModelCatalogSnapshot{}
	}
	s.detachedModelCatalogs[key] = agentproto.CloneModelCatalogSnapshot(inst.ModelCatalog)
	return backend, profileID, true
}

func (s *Service) MaterializeDetachedModelCatalog(backend agentproto.Backend, profileID string, snapshot *agentproto.ModelCatalogSnapshot) []eventcontract.Event {
	if s == nil || !usableModelCatalogSnapshot(snapshot) {
		return nil
	}
	backend = agentproto.NormalizeBackend(backend)
	if backend == agentproto.BackendCodex {
		var ok bool
		profileID, ok = s.codexProfileSupportsDetachedCatalog(profileID)
		if !ok {
			return nil
		}
	} else if backend != agentproto.BackendAntigravity {
		return nil
	}
	key := detachedModelCatalogKey(backend, profileID)
	if key == "" {
		return nil
	}
	if s.detachedModelCatalogs == nil {
		s.detachedModelCatalogs = map[string]*agentproto.ModelCatalogSnapshot{}
	}
	s.detachedModelCatalogs[key] = agentproto.CloneModelCatalogSnapshot(snapshot)
	return s.refreshOpenConfigPagesForDetachedCatalog(backend, profileID)
}

func (s *Service) refreshOpenConfigPagesForDetachedCatalog(backend agentproto.Backend, profileID string) []eventcontract.Event {
	if s == nil || s.root == nil {
		return nil
	}
	backend = agentproto.NormalizeBackend(backend)
	if backend == agentproto.BackendCodex {
		profileID = state.NormalizeDesiredCodexProfileID(profileID)
	} else {
		profileID = ""
	}
	surfaceIDs := make([]string, 0, len(s.root.Surfaces))
	for id := range s.root.Surfaces {
		surfaceIDs = append(surfaceIDs, id)
	}
	sort.Strings(surfaceIDs)

	now := s.now()
	var events []eventcontract.Event
	for _, surfaceID := range surfaceIDs {
		surface := s.root.Surfaces[surfaceID]
		if surface == nil || strings.TrimSpace(surface.AttachedInstanceID) != "" {
			continue
		}
		targetBackend, targetProfileID, ok := s.detachedModelCatalogTargetForSurface(surface, s.surfaceBackend(surface))
		if !ok || targetBackend != backend || targetProfileID != profileID {
			continue
		}
		record := s.activeConfigPage(surface)
		if record == nil || strings.TrimSpace(record.AttachedInstanceID) != "" {
			continue
		}
		if record.CommandID != control.FeishuCommandModel && record.CommandID != control.FeishuCommandReasoning {
			continue
		}
		if ev, ok := s.refreshOpenConfigPageRecord(surface, nil, record, now); ok {
			events = append(events, ev)
		}
	}
	return events
}
