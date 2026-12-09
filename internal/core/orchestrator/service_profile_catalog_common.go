package orchestrator

import (
	"fmt"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

type profileCatalogSortKey struct {
	BuiltIn bool
	Name    string
	ID      string
}

func materializeProfileCatalogRecords[T any](records []T, defaultRecord T, normalize func(T) T, idOf func(T) string) map[string]T {
	catalog := map[string]T{}
	defaultRecord = normalize(defaultRecord)
	catalog[idOf(defaultRecord)] = defaultRecord
	for _, record := range records {
		current := normalize(record)
		if id := idOf(current); id != "" {
			catalog[id] = current
		}
	}
	return catalog
}

func sortedProfileCatalogRecords[T any](catalog map[string]T, normalize func(T) T, keyOf func(T) profileCatalogSortKey) []T {
	records := make([]T, 0, len(catalog))
	for _, record := range catalog {
		records = append(records, normalize(record))
	}
	sort.SliceStable(records, func(i, j int) bool {
		return profileCatalogSortKeyLess(keyOf(records[i]), keyOf(records[j]))
	})
	return records
}

func profileCatalogSortKeyLess(left, right profileCatalogSortKey) bool {
	if left.BuiltIn != right.BuiltIn {
		return left.BuiltIn
	}
	if left.Name != right.Name {
		return left.Name < right.Name
	}
	return left.ID < right.ID
}

func buildProfileCommandOptions[T any](
	profiles []T,
	includeUnavailable bool,
	idOf func(T) string,
	nameOf func(T) string,
	availableOf func(T) bool,
	fallbackLabel string,
	fallbackID string,
) []control.CommandCatalogFormFieldOption {
	if len(profiles) == 0 {
		if !includeUnavailable {
			return nil
		}
		return []control.CommandCatalogFormFieldOption{{
			Label: fallbackLabel,
			Value: fallbackID,
		}}
	}
	labelCounts := make(map[string]int, len(profiles))
	for _, profile := range profiles {
		if !availableOf(profile) && !includeUnavailable {
			continue
		}
		label := strings.TrimSpace(nameOf(profile))
		if label == "" {
			label = strings.TrimSpace(idOf(profile))
		}
		labelCounts[label]++
	}
	options := make([]control.CommandCatalogFormFieldOption, 0, len(profiles))
	for _, profile := range profiles {
		if !availableOf(profile) && !includeUnavailable {
			continue
		}
		id := strings.TrimSpace(idOf(profile))
		label := strings.TrimSpace(nameOf(profile))
		if label == "" {
			label = id
		}
		if labelCounts[label] > 1 && !strings.EqualFold(label, id) {
			label += "（" + id + "）"
		}
		if !availableOf(profile) {
			label += "（不可用）"
		}
		options = append(options, control.CommandCatalogFormFieldOption{
			Label: label,
			Value: id,
		})
	}
	return options
}

func buildUnavailableProfileLines[T any](
	profiles []T,
	availableOf func(T) bool,
	nameOf func(T) string,
	reasonOf func(T) string,
) []string {
	lines := make([]string, 0)
	for _, profile := range profiles {
		if availableOf(profile) {
			continue
		}
		lines = append(lines, nameOf(profile)+"："+reasonOf(profile))
	}
	return lines
}

type profileSwitchTarget struct {
	ID                  string
	Label               string
	Available           bool
	UnavailableText     string
	IsCurrent           bool
	ApplyOnCurrent      bool
	CustomizeContinue   func(surface *state.SurfaceConsoleRecord, workspaceKey string, prev headlessContractSwitchContinuation) (headlessContractSwitchContinuation, []eventcontract.Event, string)
	ApplySelection      func(surface *state.SurfaceConsoleRecord, currentWorkspaceKey string)
	ReconcileGateway    func(surface *state.SurfaceConsoleRecord) []eventcontract.Event
	BeforeRestartLaunch func(surface *state.SurfaceConsoleRecord) []eventcontract.Event
}

type profileSwitchCommandSpec struct {
	Backend          agentproto.Backend
	EntityLabel      string // e.g. "Codex Profile", "OpenCode Profile", "Claude 配置"
	ModeRequiredText string
	ModeRequiredCode string
	UsageText        string
	NotFoundText     string
	NormalizeRawArg  func(string) string
	ResolveTarget    func(surface *state.SurfaceConsoleRecord, rawArg string) (profileSwitchTarget, bool)
	CurrentCode      string
	BusyText         string
	BusyCode         string
	SwitchedCode     string
}

func (s *Service) handleProfileSwitchCommand(surface *state.SurfaceConsoleRecord, action control.Action, spec profileSwitchCommandSpec) []eventcontract.Event {
	if !s.surfaceIsHeadless(surface) || s.surfaceBackend(surface) != spec.Backend {
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind: "error",
				StatusText: spec.ModeRequiredText,
			})
		}
		return notice(surface, spec.ModeRequiredCode, spec.ModeRequiredText)
	}

	parts := strings.Fields(strings.TrimSpace(action.Text))
	if len(parts) <= 1 {
		return s.openConfigCommandPageForAction(surface, action)
	}
	if len(parts) != 2 {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       spec.UsageText,
			FormDefaultValue: actionCommandArgumentText(action),
		})
	}

	target, ok := spec.ResolveTarget(surface, parts[1])
	if !ok {
		defaultValue := strings.TrimSpace(parts[1])
		if spec.NormalizeRawArg != nil {
			defaultValue = spec.NormalizeRawArg(parts[1])
		}
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       spec.NotFoundText,
			FormDefaultValue: defaultValue,
		})
	}
	if !target.Available {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			StatusKind:       "error",
			StatusText:       target.UnavailableText,
			FormDefaultValue: strings.TrimSpace(target.ID),
		})
	}

	currentWorkspaceKey := normalizeWorkspaceClaimKey(s.surfaceCurrentWorkspaceKey(surface))
	hasDetachedWorkspaceToLaunch := currentWorkspaceKey != "" && surface.AttachedInstanceID == "" && surface.PendingHeadless == nil
	if target.IsCurrent && !hasDetachedWorkspaceToLaunch {
		if target.ApplyOnCurrent && target.ApplySelection != nil {
			target.ApplySelection(surface, currentWorkspaceKey)
		}
		text := fmt.Sprintf("当前已在使用 %s：%s。", spec.EntityLabel, target.Label)
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "info",
				StatusText: text,
			})
		}
		return notice(surface, spec.CurrentCode, text)
	}

	if blocked := s.blockRouteMutation(surface); blocked != nil {
		if commandCardOwnsInlineResult(action) {
			text := ""
			if len(blocked) > 0 && blocked[0].Notice != nil {
				text = blocked[0].Notice.Text
			}
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind: "error",
				StatusText: text,
			})
		}
		return blocked
	}

	inst := s.root.Instances[surface.AttachedInstanceID]
	if surface.PendingHeadless != nil || s.surfaceHasLiveRemoteWork(surface) || s.surfaceNeedsDelayedDetach(surface, inst) {
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				StatusKind: "error",
				StatusText: spec.BusyText,
			})
		}
		return notice(surface, spec.BusyCode, spec.BusyText)
	}

	continuation := s.buildHeadlessContractSwitchContinuation(surface, currentWorkspaceKey, spec.Backend)
	var (
		extraResumeEvents []eventcontract.Event
		restartSuffix     string
	)
	if target.CustomizeContinue != nil {
		continuation, extraResumeEvents, restartSuffix = target.CustomizeContinue(surface, currentWorkspaceKey, continuation)
	}
	events := s.discardDrafts(surface)
	events = s.queueHeadlessContractRestart(events, surface, continuation)
	events = append(events, s.finalizeDetachedSurface(surface)...)
	if target.ApplySelection != nil {
		target.ApplySelection(surface, currentWorkspaceKey)
	}
	accessNote := s.applyResolvedAccessOnlyToSurface(surface, s.surfaceBackend(surface), true)
	prefNotes := appendPreferenceNotes("", accessNote)
	var reconcileEvents []eventcontract.Event
	if target.ReconcileGateway != nil {
		reconcileEvents = target.ReconcileGateway(surface)
	} else {
		reconcileEvents = s.reconcileGatewayHeadlessSurfacesAfterContractChange(surface)
	}
	if currentWorkspaceKey == "" {
		text := fmt.Sprintf("已切换到 %s：%s。当前没有接管中的工作区。%s", spec.EntityLabel, target.Label, prefNotes)
		if commandCardOwnsInlineResult(action) {
			return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
				Sealed:     true,
				StatusKind: "success",
				StatusText: text,
			}, append(events, reconcileEvents...)...)
		}
		return append(append(events, reconcileEvents...), notice(surface, spec.SwitchedCode, text)...)
	}

	s.transitionSurfaceRouteCore(surface, nil, surfaceRouteCoreState{WorkspaceKey: currentWorkspaceKey})
	if target.BeforeRestartLaunch != nil {
		if blocked := target.BeforeRestartLaunch(surface); len(blocked) != 0 {
			return append(events, blocked...)
		}
	}
	resumeEvents := s.restartHeadlessContractContinuation(surface, continuation)
	if len(extraResumeEvents) > 0 {
		resumeEvents = append(extraResumeEvents, resumeEvents...)
	}
	statusText := fmt.Sprintf("已切换到 %s：%s。正在重新准备当前工作区。%s", spec.EntityLabel, target.Label, prefNotes)
	if restartSuffix != "" {
		statusText = fmt.Sprintf("已切换到 %s：%s。%s%s", spec.EntityLabel, target.Label, restartSuffix, prefNotes)
	}
	if commandCardOwnsInlineResult(action) {
		return s.inlineCommandCardEvents(surface, action, control.FeishuCatalogConfigView{
			Sealed:     true,
			StatusKind: "success",
			StatusText: statusText,
		}, append(append(events, reconcileEvents...), resumeEvents...)...)
	}
	events = append(append(events, reconcileEvents...), notice(surface, spec.SwitchedCode, statusText)...)
	return append(events, resumeEvents...)
}
