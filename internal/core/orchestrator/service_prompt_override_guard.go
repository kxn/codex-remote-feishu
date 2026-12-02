package orchestrator

import (
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

type promptOverrideGuardResult struct {
	Backend          agentproto.Backend
	DroppedModel     bool
	DroppedReasoning bool
	Model            string
	FixedModel       string
	ReasoningModel   string
	ReasoningEffort  string
	SupportedEfforts []string
}

func (s *Service) sanitizePromptOverridesForDispatch(surface *state.SurfaceConsoleRecord, dispatchPlan agentproto.PromptDispatchPlan, override state.ModelConfigRecord) (state.ModelConfigRecord, promptOverrideGuardResult) {
	if surface == nil {
		return compactPromptOverride(override), promptOverrideGuardResult{}
	}
	inst := s.root.Instances[surface.AttachedInstanceID]
	backend := s.promptConfigBackend(inst, surface)
	override = compactPromptOverrideForBackend(backend, override)
	if !state.BackendAcceptsFeishuPromptOverrides(backend) {
		if agentproto.NormalizeBackend(backend) == agentproto.BackendOpenCode {
			normalized := state.NormalizePromptOverrideForBackend(backend, override)
			normalized.AccessMode = ""
			override = compactPromptOverride(normalized)
			if strings.TrimSpace(override.ReasoningEffort) == "" {
				return override, promptOverrideGuardResult{}
			}
			validationModel := override.Model
			if strings.TrimSpace(validationModel) == "" {
				validationModel = s.threadObservedModel(inst, agentproto.NormalizePromptDispatchPlan(dispatchPlan).EffectiveExecutionThreadID())
			}
			validation := s.checkModelReasoningSupport(inst, backend, validationModel, override.ReasoningEffort)
			if validation.Support != modelReasoningSupported {
				guard := promptOverrideGuardResult{
					Backend:          agentproto.BackendOpenCode,
					DroppedReasoning: true,
					Model:            strings.TrimSpace(validationModel),
					ReasoningModel:   strings.TrimSpace(validationModel),
					ReasoningEffort:  strings.TrimSpace(override.ReasoningEffort),
					SupportedEfforts: append([]string(nil), validation.SupportedEfforts...),
				}
				override.ReasoningEffort = ""
				return compactPromptOverride(override), guard
			}
			return compactPromptOverride(override), promptOverrideGuardResult{}
		}
		return state.ModelConfigRecord{}, promptOverrideGuardResult{}
	}
	if agentproto.NormalizeBackend(backend) == agentproto.BackendClaude {
		if effort := strings.TrimSpace(override.ReasoningEffort); effort != "" {
			normalized, ok := control.NormalizeReasoningEffortForBackend(agentproto.BackendClaude, effort)
			if !ok {
				override.ReasoningEffort = ""
				return compactPromptOverride(override), promptOverrideGuardResult{
					Backend:          agentproto.BackendClaude,
					DroppedReasoning: true,
					ReasoningEffort:  effort,
					SupportedEfforts: []string{"low", "medium", "high", "max"},
				}
			}
			override.ReasoningEffort = normalized
		}
		return compactPromptOverride(override), promptOverrideGuardResult{}
	}
	if agentproto.NormalizeBackend(backend) == agentproto.BackendCodex {
		if profile, ok := s.surfaceCodexProfileSummary(surface); ok {
			if fixedModel, fixed := fixedCodexAPIProfileModel(profile); fixed {
				overrideModel := strings.TrimSpace(override.Model)
				overrideEffort := strings.TrimSpace(override.ReasoningEffort)
				override.Model = ""
				override.ReasoningEffort = ""
				if overrideModel != "" && !strings.EqualFold(overrideModel, fixedModel) {
					return compactPromptOverride(override), promptOverrideGuardResult{
						Backend:         agentproto.BackendCodex,
						DroppedModel:    true,
						Model:           overrideModel,
						FixedModel:      fixedModel,
						ReasoningEffort: overrideEffort,
					}
				}
				return compactPromptOverride(override), promptOverrideGuardResult{}
			}
		}
	}
	if normalizedBackend := agentproto.NormalizeBackend(backend); normalizedBackend == agentproto.BackendAntigravity || normalizedBackend == agentproto.BackendDeepSeek {
		if effort := strings.TrimSpace(override.ReasoningEffort); effort != "" {
			normalized, ok := control.NormalizeReasoningEffortForBackend(normalizedBackend, effort)
			if !ok {
				supported := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
				if normalizedBackend == agentproto.BackendDeepSeek {
					supported = []string{"off", "low", "medium", "high", "xhigh", "max"}
				}
				override.ReasoningEffort = ""
				return compactPromptOverrideForBackend(backend, override), promptOverrideGuardResult{
					Backend:          normalizedBackend,
					DroppedReasoning: true,
					ReasoningEffort:  effort,
					SupportedEfforts: supported,
				}
			}
			override.ReasoningEffort = normalized
		}
	}
	guard := promptOverrideGuardResult{Backend: agentproto.NormalizeBackend(backend)}
	if model := strings.TrimSpace(override.Model); model != "" && modelMissingFromCompleteCatalog(inst, model) {
		guard.DroppedModel = true
		guard.Model = model
		override.Model = ""
	}
	if effort := strings.TrimSpace(override.ReasoningEffort); effort != "" {
		effectiveModel := strings.TrimSpace(override.Model)
		if effectiveModel == "" {
			effectiveModel = s.threadObservedModel(inst, agentproto.NormalizePromptDispatchPlan(dispatchPlan).EffectiveExecutionThreadID())
		}
		validation := s.checkModelReasoningSupport(inst, backend, effectiveModel, effort)
		if validation.Support == modelReasoningUnsupported {
			guard.DroppedReasoning = true
			guard.ReasoningModel = strings.TrimSpace(validation.Model)
			guard.ReasoningEffort = effort
			guard.SupportedEfforts = append([]string(nil), validation.SupportedEfforts...)
			override.ReasoningEffort = ""
		}
	}
	return compactPromptOverrideForBackend(backend, override), guard
}

func (s *Service) threadObservedModel(inst *state.InstanceRecord, threadID string) string {
	if inst == nil {
		return ""
	}
	thread := inst.Threads[strings.TrimSpace(threadID)]
	if thread == nil {
		return ""
	}
	if strings.TrimSpace(thread.ExplicitModel) != "" {
		return strings.TrimSpace(thread.ExplicitModel)
	}
	if thread.ThreadSettings != nil && strings.TrimSpace(thread.ThreadSettings.Model) != "" {
		return strings.TrimSpace(thread.ThreadSettings.Model)
	}
	return ""
}

func (s *Service) modelReasoningGuardNoticeEvent(surface *state.SurfaceConsoleRecord, guard promptOverrideGuardResult) eventcontract.Event {
	model := strings.TrimSpace(xutil.FirstNonEmpty(guard.ReasoningModel, guard.Model))
	effort := strings.TrimSpace(guard.ReasoningEffort)
	text := "当前模型不支持已保存的推理强度覆盖，已改用模型默认思考强度。"
	if model != "" && effort != "" {
		text = "当前模型 " + model + " 不支持已保存的推理强度 " + effort + "，已改用模型默认思考强度。"
	} else if effort != "" {
		text = "当前不支持已保存的推理强度 " + effort + "，已改用模型默认思考强度。"
	}
	if len(guard.SupportedEfforts) != 0 {
		text += " 当前模型支持：" + strings.Join(guard.SupportedEfforts, "、") + "。"
	}
	notice := control.Notice{
		Code:             "prompt_override_reasoning_dropped",
		Text:             text,
		DeliveryClass:    control.NoticeDeliveryClassGlobalRuntime,
		DeliveryFamily:   control.NoticeDeliveryFamilyPromptOverrideGuard,
		DeliveryDedupKey: "prompt_override_guard:" + string(guard.Backend) + ":" + model + ":" + effort,
	}
	if s != nil && s.surfaceCanWriteBotCapabilitySettings(surface) {
		notice.ActionBackend = guard.Backend
		notice.ActionButtons = []control.CommandCatalogButton{{
			Label:       "调整推理强度",
			Kind:        control.CommandCatalogButtonAction,
			CommandID:   control.FeishuCommandReasoning,
			CommandText: "/reasoning",
			Style:       "primary",
		}}
	} else if surfaceFeishuRoomID(surface) != "" {
		notice.Text += " 如需调整，请在和机器人的私聊中使用 `/reasoning`。"
	}
	return surfaceEventFromPayload(surface, eventcontract.NoticePayload{Notice: notice}, eventcontract.EventMeta{})
}

func (s *Service) modelOverrideGuardNoticeEvent(surface *state.SurfaceConsoleRecord, guard promptOverrideGuardResult) eventcontract.Event {
	model := strings.TrimSpace(guard.Model)
	fixedModel := strings.TrimSpace(guard.FixedModel)
	notice := control.Notice{
		Code:             "prompt_override_model_dropped",
		DeliveryClass:    control.NoticeDeliveryClassGlobalRuntime,
		DeliveryFamily:   control.NoticeDeliveryFamilyPromptOverrideGuard,
		DeliveryDedupKey: "prompt_override_model:" + string(guard.Backend) + ":" + model + ":" + fixedModel,
	}
	if fixedModel != "" {
		notice.Text = "当前 Codex Profile 使用固定模型，已忽略不匹配的模型覆盖。"
		if model != "" {
			notice.Text = "当前 Codex Profile 使用固定模型 " + fixedModel + "，已忽略不匹配的模型覆盖 " + model + "。"
		}
	} else {
		notice.Text = "当前可用模型列表已不包含已保存的模型覆盖，已自动切回默认模型。"
		if model != "" {
			notice.Text = "当前可用模型列表已不包含已保存的模型 " + model + "，已自动切回默认模型。"
		}
		if s != nil && s.surfaceCanWriteBotCapabilitySettings(surface) {
			notice.ActionBackend = guard.Backend
			notice.ActionButtons = []control.CommandCatalogButton{{
				Label:       "重选模型",
				Kind:        control.CommandCatalogButtonAction,
				CommandID:   control.FeishuCommandModel,
				CommandText: "/model",
				Style:       "primary",
			}}
		} else if surfaceFeishuRoomID(surface) != "" {
			notice.Text += " 如需重新指定，请在和机器人的私聊中使用 `/model`。"
		}
	}
	return surfaceEventFromPayload(surface, eventcontract.NoticePayload{Notice: notice}, eventcontract.EventMeta{})
}
