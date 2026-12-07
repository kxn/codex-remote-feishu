package orchestrator

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func configPageSupportsLiveRefresh(commandID string) bool {
	switch strings.TrimSpace(commandID) {
	case control.FeishuCommandModel,
		control.FeishuCommandReasoning,
		control.FeishuCommandAccess,
		control.FeishuCommandPlan:
		return true
	default:
		return false
	}
}

func configPageRefreshesOnEvent(commandID string, isCatalog bool) bool {
	commandID = strings.TrimSpace(commandID)
	if isCatalog {
		return commandID == control.FeishuCommandModel || commandID == control.FeishuCommandReasoning
	}
	return configPageSupportsLiveRefresh(commandID)
}

func configPageRenderFingerprint(page control.FeishuPageView) string {
	normalized := control.NormalizeFeishuPageView(page)
	payload, err := json.Marshal(struct {
		CommandID       string
		Title           string
		ThemeKey        string
		DisplayStyle    control.CommandCatalogDisplayStyle
		Interactive     bool
		Sealed          bool
		SummarySections []control.FeishuCardTextSection
		BodySections    []control.FeishuCardTextSection
		NoticeSections  []control.FeishuCardTextSection
		Sections        []control.CommandCatalogSection
		RelatedButtons  []control.CommandCatalogButton
	}{
		CommandID:       normalized.CommandID,
		Title:           normalized.Title,
		ThemeKey:        normalized.ThemeKey,
		DisplayStyle:    normalized.DisplayStyle,
		Interactive:     normalized.Interactive,
		Sealed:          normalized.Sealed,
		SummarySections: normalized.SummarySections,
		BodySections:    normalized.BodySections,
		NoticeSections:  normalized.NoticeSections,
		Sections:        normalized.Sections,
		RelatedButtons:  normalized.RelatedButtons,
	})
	if err != nil {
		return ""
	}
	return string(payload)
}

func (s *Service) trackOpenConfigPage(
	surface *state.SurfaceConsoleRecord,
	action control.Action,
	view control.FeishuCatalogView,
	page *control.FeishuPageView,
) {
	if s == nil || surface == nil || view.Config == nil || page == nil {
		return
	}
	if view.Config.Sealed || view.Config.RequiresAttachment || !configPageSupportsLiveRefresh(view.Config.CommandID) {
		s.clearSurfaceConfigPage(surface)
		return
	}

	flow := s.activeCommandLauncherFlow(surface)
	fromMenu := flow != nil && flow.Role == frontstageFlowRoleLauncher
	menuFlowID := ""
	trackingKey := strings.TrimSpace(page.TrackingKey)
	msgID := ""
	if commandCardOwnsInlineResult(action) {
		msgID = strings.TrimSpace(action.MessageID)
	}
	if fromMenu {
		menuFlowID = strings.TrimSpace(flow.FlowID)
		if trackingKey == "" {
			trackingKey = menuFlowID
		}
		if commandCardOwnsInlineResult(action) {
			msgID = xutil.FirstNonEmpty(msgID, strings.TrimSpace(flow.MessageID))
			if strings.TrimSpace(flow.MessageID) == "" && msgID != "" {
				flow.MessageID = msgID
			}
		}
	}
	if trackingKey == "" {
		trackingKey = s.pickers.nextLauncherFlowToken()
	}

	page.TrackingKey = trackingKey
	page.Patchable = true

	now := s.now()
	s.setActiveConfigPage(surface, &activeConfigPageRecord{
		TrackingKey:             trackingKey,
		CommandID:               strings.TrimSpace(view.Config.CommandID),
		MessageID:               msgID,
		FromMenu:                fromMenu,
		MenuFlowID:              menuFlowID,
		CatalogFamilyID:         strings.TrimSpace(view.Config.CatalogFamilyID),
		CatalogVariantID:        strings.TrimSpace(view.Config.CatalogVariantID),
		CatalogBackend:          view.Config.CatalogBackend,
		FormCursor:              view.Config.FormCursor,
		FormDefaultValue:        strings.TrimSpace(view.Config.FormDefaultValue),
		AttachedInstanceID:      strings.TrimSpace(surface.AttachedInstanceID),
		LastRenderedFingerprint: configPageRenderFingerprint(*page),
		CreatedAt:               now,
		ExpiresAt:               now.Add(defaultTargetPickerTTL),
	})
}

func (s *Service) refreshOpenConfigPagesForInstance(inst *state.InstanceRecord, isCatalog bool) []eventcontract.Event {
	if s == nil || s.root == nil || inst == nil {
		return nil
	}
	instanceID := strings.TrimSpace(inst.InstanceID)
	if instanceID == "" {
		return nil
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
		if surface == nil || strings.TrimSpace(surface.AttachedInstanceID) != instanceID {
			continue
		}
		record := s.activeConfigPage(surface)
		if record == nil {
			continue
		}
		if strings.TrimSpace(record.AttachedInstanceID) != instanceID {
			s.clearSurfaceConfigPage(surface)
			continue
		}
		if !configPageRefreshesOnEvent(record.CommandID, isCatalog) {
			continue
		}
		if ev, ok := s.refreshOpenConfigPageRecord(surface, inst, record, now); ok {
			events = append(events, ev)
		}
	}
	return events
}

func (s *Service) refreshOpenConfigPageRecord(
	surface *state.SurfaceConsoleRecord,
	inst *state.InstanceRecord,
	record *activeConfigPageRecord,
	now time.Time,
) (eventcontract.Event, bool) {
	if surface == nil || record == nil {
		return eventcontract.Event{}, false
	}
	if !record.ExpiresAt.IsZero() && !record.ExpiresAt.After(now) {
		s.clearSurfaceConfigPage(surface)
		return eventcontract.Event{}, false
	}
	if record.CatalogBackend != "" && agentproto.NormalizeBackend(s.promptConfigBackend(inst, surface)) != agentproto.NormalizeBackend(record.CatalogBackend) {
		s.clearSurfaceConfigPage(surface)
		return eventcontract.Event{}, false
	}
	if strings.TrimSpace(record.MessageID) == "" {
		return eventcontract.Event{}, false
	}
	var relatedButtons []control.CommandCatalogButton
	if record.FromMenu {
		flow := s.activeCommandLauncherFlow(surface)
		if flow == nil || flow.Role != frontstageFlowRoleLauncher ||
			flow.LauncherPhase != commandLauncherPhaseConfig ||
			strings.TrimSpace(flow.FlowID) != strings.TrimSpace(record.MenuFlowID) {
			s.clearSurfaceConfigPage(surface)
			return eventcontract.Event{}, false
		}
		relatedButtons = []control.CommandCatalogButton{{
			Label:       "返回菜单",
			Kind:        control.CommandCatalogButtonAction,
			CommandText: s.commandLauncherBackCommand(surface),
		}}
	}
	flowDef, ok := control.FeishuConfigFlowDefinitionByCommandID(record.CommandID)
	if !ok {
		return eventcontract.Event{}, false
	}
	view := s.buildConfigCommandViewState(surface, flowDef, control.FeishuCatalogConfigView{
		CommandID:        record.CommandID,
		CatalogFamilyID:  record.CatalogFamilyID,
		CatalogVariantID: record.CatalogVariantID,
		CatalogBackend:   record.CatalogBackend,
		FormCursor:       record.FormCursor,
		FormDefaultValue: record.FormDefaultValue,
	})
	if view.Config == nil || view.Config.RequiresAttachment || view.Config.Sealed {
		return eventcontract.Event{}, false
	}
	page := control.NormalizeFeishuPageView(s.commandPageFromView(surface, view))
	page.RelatedButtons = relatedButtons
	page.MessageID = strings.TrimSpace(record.MessageID)
	page.TrackingKey = strings.TrimSpace(record.TrackingKey)
	page.Patchable = true
	page = control.NormalizeFeishuPageView(page)

	fp := configPageRenderFingerprint(page)
	if fp != "" && fp == record.LastRenderedFingerprint {
		return eventcontract.Event{}, false
	}
	record.LastRenderedFingerprint = fp
	return s.anchoredPageUpdateEvent(surface, page), true
}
