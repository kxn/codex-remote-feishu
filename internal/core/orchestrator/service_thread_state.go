package orchestrator

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func (s *Service) applyThreadLifecycleUpdate(instanceID string, event agentproto.Event) []eventcontract.Event {
	inst := s.root.Instances[instanceID]
	if inst == nil {
		return nil
	}
	update := agentproto.NormalizeThreadLifecycleUpdate(event.ThreadLifecycle)
	if update == nil {
		update = agentproto.NormalizeThreadLifecycleUpdate(&agentproto.ThreadLifecycleUpdate{
			ThreadID: event.ThreadID,
			Action:   agentproto.NormalizeThreadLifecycleAction(string(event.Action)),
		})
	}
	if update == nil {
		return nil
	}
	thread := s.ensureThread(inst, update.ThreadID)
	thread.LifecycleState = agentproto.CloneThreadLifecycleUpdate(update)
	switch update.Action {
	case agentproto.ThreadLifecycleArchived:
		thread.Archived = true
	case agentproto.ThreadLifecycleUnarchived:
		thread.Archived = false
	case agentproto.ThreadLifecycleDeleted:
		thread.Archived = true
		return s.clearDeletedThreadSelection(instanceID, update.ThreadID)
	case agentproto.ThreadLifecycleClosed:
		markThreadNotLoaded(thread)
	}
	return nil
}

func (s *Service) clearDeletedThreadSelection(instanceID, threadID string) []eventcontract.Event {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil
	}
	var events []eventcontract.Event
	for _, surface := range s.root.Surfaces {
		if surface == nil || surface.AttachedInstanceID != instanceID || surface.SelectedThreadID != threadID {
			continue
		}
		inst := s.root.Instances[instanceID]
		if s.transitionSurfaceRouteCore(surface, inst, surfaceRouteCoreState{
			AttachedInstanceID: instanceID,
			RouteMode:          state.RouteModeUnbound,
		}) {
			events = append(events, s.codexLiveSubscriptionDeltaEvents(surface, instanceID, threadID, "", "")...)
		}
	}
	return events
}

func (s *Service) applyThreadGoalUpdate(instanceID string, event agentproto.Event) []eventcontract.Event {
	inst := s.root.Instances[instanceID]
	if inst == nil {
		return nil
	}
	update := agentproto.NormalizeThreadGoalUpdate(event.ThreadGoal)
	if update == nil {
		tokenBudget := lookupIntMetadata(event.Metadata, "tokenBudget")
		var budgetPtr *int64
		if tokenBudget != 0 {
			budgetPtr = &tokenBudget
		}
		update = agentproto.NormalizeThreadGoalUpdate(&agentproto.ThreadGoalUpdate{
			ThreadID:        event.ThreadID,
			TurnID:          event.TurnID,
			Objective:       event.Name,
			Status:          event.Status,
			TokenBudget:     budgetPtr,
			TokensUsed:      lookupIntMetadata(event.Metadata, "tokensUsed"),
			TimeUsedSeconds: lookupIntMetadata(event.Metadata, "timeUsedSeconds"),
		})
	}
	if update == nil {
		return nil
	}
	thread := s.ensureThread(inst, update.ThreadID)
	thread.ThreadGoal = agentproto.CloneThreadGoalUpdate(update)
	return nil
}

func (s *Service) applyThreadSettingsUpdate(instanceID string, event agentproto.Event) []eventcontract.Event {
	inst := s.root.Instances[instanceID]
	if inst == nil {
		return nil
	}
	if event.ThreadSettings == nil &&
		strings.TrimSpace(event.Model) == "" &&
		strings.TrimSpace(event.ReasoningEffort) == "" &&
		strings.TrimSpace(event.AccessMode) == "" &&
		strings.TrimSpace(event.PlanMode) != "" {
		if threadID := strings.TrimSpace(event.ThreadID); threadID != "" {
			thread := s.ensureThread(inst, threadID)
			applyObservedPlanMode(thread, event.PlanMode)
		}
		return nil
	}
	update := agentproto.NormalizeThreadSettingsUpdate(event.ThreadSettings)
	if update == nil {
		update = agentproto.NormalizeThreadSettingsUpdate(&agentproto.ThreadSettingsUpdate{
			ThreadID:        event.ThreadID,
			Model:           event.Model,
			ReasoningEffort: event.ReasoningEffort,
			ApprovalPolicy:  event.AccessMode,
			Sandbox:         event.PlanMode,
		})
	}
	if update == nil {
		return nil
	}
	thread := s.ensureThread(inst, update.ThreadID)
	thread.ThreadSettings = agentproto.CloneThreadSettingsUpdate(update)
	if update.Model != "" {
		thread.ExplicitModel = update.Model
	}
	if update.ReasoningEffort != "" {
		thread.ExplicitReasoningEffort = update.ReasoningEffort
	}
	if update.ApprovalPolicy != "" {
		if access := agentproto.NormalizeAccessMode(update.ApprovalPolicy); access != "" {
			thread.ObservedAccessMode = access
		}
	}
	if strings.TrimSpace(event.PlanMode) != "" {
		applyObservedPlanMode(thread, event.PlanMode)
	}
	return nil
}

func applyObservedPlanMode(thread *state.ThreadRecord, value string) {
	if thread == nil {
		return
	}
	raw := normalizeObservedPlanModeValue(value)
	if raw == "" {
		return
	}
	thread.ObservedPlanModeRaw = raw
	if mode, ok := observedPlanModeSetting(raw); ok {
		thread.ObservedPlanMode = mode
		return
	}
	thread.ObservedPlanMode = ""
}

func normalizeObservedPlanModeValue(value string) string {
	trimmed := strings.TrimSpace(value)
	switch strings.ToLower(trimmed) {
	case "on", "plan":
		return string(state.PlanModeSettingOn)
	case "off", "build":
		return string(state.PlanModeSettingOff)
	default:
		return trimmed
	}
}

func observedPlanModeSetting(value string) (state.PlanModeSetting, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case string(state.PlanModeSettingOn), "plan":
		return state.PlanModeSettingOn, true
	case string(state.PlanModeSettingOff), "build":
		return state.PlanModeSettingOff, true
	default:
		return "", false
	}
}

func lookupIntMetadata(metadata map[string]any, key string) int64 {
	if metadata == nil {
		return 0
	}
	switch value := metadata[key].(type) {
	case int:
		return int64(value)
	case int32:
		return int64(value)
	case int64:
		return value
	case float64:
		return int64(value)
	default:
		return 0
	}
}
