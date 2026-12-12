package orchestrator

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

const modelCatalogMenuOptionLimit = 50

const modelReasoningAutoOptionValue = "clear"

type modelReasoningSupport int

const (
	modelReasoningUnknown modelReasoningSupport = iota
	modelReasoningSupported
	modelReasoningUnsupported
)

type modelReasoningValidation struct {
	Support          modelReasoningSupport
	Model            string
	Effort           string
	SupportedEfforts []string
	DefaultEffort    string
	Detail           string
}

func (s *Service) applyModelCatalogUpdated(inst *state.InstanceRecord, event agentproto.Event) {
	if inst == nil || event.ModelCatalog == nil {
		return
	}
	incoming := agentproto.CloneModelCatalogSnapshot(event.ModelCatalog)
	if incoming.RefreshedAt.IsZero() {
		incoming.RefreshedAt = s.now().UTC()
	}
	if incoming.ErrorMessage != "" || incoming.Unsupported {
		if inst.ModelCatalog == nil || len(inst.ModelCatalog.Entries) == 0 {
			inst.ModelCatalog = incoming
			return
		}
		preserved := agentproto.CloneModelCatalogSnapshot(inst.ModelCatalog)
		preserved.ErrorMessage = incoming.ErrorMessage
		preserved.Unsupported = incoming.Unsupported
		preserved.RefreshedAt = incoming.RefreshedAt
		inst.ModelCatalog = preserved
		return
	}
	inst.ModelCatalog = incoming
	s.cacheDetachedModelCatalogFromInstance(inst)
}

func (s *Service) modelCatalogCommandOptions(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord) ([]control.CommandCatalogFormFieldOption, bool) {
	backend := s.promptConfigBackend(inst, surface)
	if backend == agentproto.BackendCodex {
		profile, ok := s.surfaceCodexProfileSummary(surface)
		if ok {
			if model, fixed := fixedCodexAPIProfileModel(profile); fixed {
				return []control.CommandCatalogFormFieldOption{{
					Label: model,
					Value: model,
				}}, false
			}
		}
	}
	catalogInst := s.modelCatalogInstanceForSurface(surface, inst, backend)
	if catalogInst == nil || catalogInst.ModelCatalog == nil || len(catalogInst.ModelCatalog.Entries) == 0 {
		return nil, false
	}
	entries := make([]agentproto.ModelCatalogEntry, 0, len(catalogInst.ModelCatalog.Entries))
	labelCounts := map[string]int{}
	for _, entry := range catalogInst.ModelCatalog.Entries {
		model := strings.TrimSpace(entry.Model)
		if model == "" || entry.Hidden {
			continue
		}
		entry.Model = model
		entry.DisplayName = strings.TrimSpace(entry.DisplayName)
		entries = append(entries, entry)
		labelCounts[modelCatalogOptionBaseLabel(entry)]++
	}
	options := make([]control.CommandCatalogFormFieldOption, 0, len(entries))
	for _, entry := range entries {
		if len(options) >= modelCatalogMenuOptionLimit {
			break
		}
		label := modelCatalogOptionBaseLabel(entry)
		if labelCounts[label] > 1 && !strings.EqualFold(label, entry.Model) {
			label = fmt.Sprintf("%s（%s）", label, entry.Model)
		}
		options = append(options, control.CommandCatalogFormFieldOption{
			Label: label,
			Value: entry.Model,
		})
	}
	return options, len(entries) > modelCatalogMenuOptionLimit
}

func (s *Service) modelReasoningCommandOptions(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, backend agentproto.Backend, model string) ([]control.CommandCatalogFormFieldOption, string, string) {
	backend = agentproto.NormalizeBackend(backend)
	if backend == agentproto.BackendCodex {
		profile, ok := s.surfaceCodexProfileSummary(surface)
		if ok {
			if fixedModel, fixed := fixedCodexAPIProfileModel(profile); fixed {
				options := modelReasoningAutomaticOptions()
				if effort := fixedCodexAPIProfileReasoning(profile); effort != "" {
					options = append(options, control.CommandCatalogFormFieldOption{
						Label: effort,
						Value: effort,
					})
					return options, "info", "当前 Codex Profile 使用固定模型 " + fixedModel + "；推理强度来自 Profile 配置。"
				}
				return options, "info", "当前 Codex Profile 使用固定模型 " + fixedModel + "；未配置固定推理强度时将保持自动。"
			}
		}
	}
	model = strings.TrimSpace(model)
	catalogInst := s.modelCatalogInstanceForSurface(surface, inst, backend)
	openCode := backend == agentproto.BackendOpenCode
	var (
		entry agentproto.ModelCatalogEntry
		found bool
	)
	if model == "" {
		if openCode {
			return modelReasoningAutomaticOptions(), "info", "当前 OpenCode session 还没有观察到模型；暂时不能修改推理强度。"
		}
		if fallbackEntry, ok := defaultCatalogModelEntry(catalogInst); ok {
			entry = fallbackEntry
			found = true
		} else {
			return modelReasoningAutomaticOptions(), "info", "当前模型尚未明确；卡片只提供自动，若确定底层支持，可手动发送 /reasoning <effort>。"
		}
	} else {
		if modelReasoningCatalogUnavailable(catalogInst) {
			if openCode {
				return modelReasoningAutomaticOptions(), "info", openCodeReasoningLookupStatusText(catalogInst, model)
			}
			return modelReasoningAutomaticOptions(), "info", modelReasoningLookupStatusText(catalogInst, backend, model)
		}
		entry, found = modelCatalogEntryForModel(catalogInst, model)
		if !found {
			if openCode {
				return modelReasoningAutomaticOptions(), "info", openCodeReasoningLookupStatusText(catalogInst, model)
			}
			return modelReasoningAutomaticOptions(), "info", modelReasoningLookupStatusText(catalogInst, backend, model)
		}
	}
	efforts := modelReasoningSupportedEfforts(entry)
	if len(efforts) == 0 {
		if openCode {
			return modelReasoningAutomaticOptions(), "info", "当前 OpenCode session/model 没有声明可用推理强度；暂时不能修改推理强度。"
		}
		if antigravityModelHasNoSupportedEfforts(catalogInst, backend, entry) {
			return modelReasoningAutomaticOptions(), "info", "当前模型不支持手动设置思考强度，将保持自动。"
		}
		return modelReasoningAutomaticOptions(), "info", "当前模型没有声明可用推理强度；卡片只提供自动，若确定底层支持，可手动发送 /reasoning <effort>。"
	}
	options := make([]control.CommandCatalogFormFieldOption, 0, len(efforts)+1)
	options = append(options, modelReasoningAutomaticOptions()...)
	for _, effort := range efforts {
		options = append(options, control.CommandCatalogFormFieldOption{
			Label: effort,
			Value: effort,
		})
	}
	if defaultEffort := normalizeModelReasoningEffort(entry.DefaultReasoningEffort); defaultEffort != "" {
		if openCode {
			return options, "info", "当前 OpenCode session 默认推理强度为 " + defaultEffort + "；不设置覆盖时将保持自动。"
		}
		return options, "info", "当前模型默认推理强度由 " + agentproto.BackendDisplayName(backend) + " 决定；不设置覆盖时将保持自动。"
	}
	return options, "", ""
}

func openCodeReasoningLookupStatusText(inst *state.InstanceRecord, model string) string {
	if inst == nil {
		return "当前还没有接管 OpenCode 实例；暂时不能修改推理强度。"
	}
	if inst.ModelCatalog == nil {
		return "正在等待 OpenCode ACP 上报 `effort` 配置；刷新完成前暂时不能修改推理强度。"
	}
	if inst.ModelCatalog.Unsupported {
		return "当前 OpenCode session 暂不支持动态配置列表；暂时不能修改推理强度。"
	}
	if strings.TrimSpace(inst.ModelCatalog.ErrorMessage) != "" {
		return "OpenCode 动态配置列表刷新失败；暂时不能修改推理强度。"
	}
	if len(inst.ModelCatalog.Entries) == 0 {
		return "当前 OpenCode 动态配置列表为空；暂时不能修改推理强度。"
	}
	if strings.TrimSpace(model) == "" {
		return "当前 OpenCode session 还没有观察到模型；暂时不能修改推理强度。"
	}
	if strings.TrimSpace(inst.ModelCatalog.NextCursor) != "" {
		return "当前模型不在已加载的 OpenCode 动态配置列表片段中；暂时不能修改推理强度。"
	}
	return "当前模型没有声明 OpenCode ACP `effort` 配置；暂时不能修改推理强度。"
}

func modelReasoningAutomaticOptions() []control.CommandCatalogFormFieldOption {
	return []control.CommandCatalogFormFieldOption{{
		Label: "自动",
		Value: modelReasoningAutoOptionValue,
	}}
}

func (s *Service) validateReasoningEffortForPromptModel(inst *state.InstanceRecord, backend agentproto.Backend, model, effort string) modelReasoningValidation {
	effort = normalizeModelReasoningEffort(effort)
	model = strings.TrimSpace(model)
	if effort == "" {
		return modelReasoningValidation{
			Support: modelReasoningUnsupported,
			Model:   model,
			Detail:  "推理强度不能为空。",
		}
	}
	if isClearCommand(effort) {
		return modelReasoningValidation{
			Support: modelReasoningUnsupported,
			Model:   model,
			Effort:  effort,
			Detail:  "如需清除推理强度，请使用 /reasoning clear；如需清除模型和推理强度，请使用 /model clear。",
		}
	}
	if agentproto.NormalizeBackend(backend) == agentproto.BackendClaude {
		normalized, ok := control.NormalizeReasoningEffortForBackend(backend, effort)
		if !ok {
			return modelReasoningValidation{
				Support: modelReasoningUnsupported,
				Model:   model,
				Effort:  effort,
				Detail:  "推理强度建议使用 " + control.ReasoningEffortHintForBackend(backend) + "。",
			}
		}
		return modelReasoningValidation{
			Support: modelReasoningUnknown,
			Model:   model,
			Effort:  normalized,
		}
	}
	if agentproto.NormalizeBackend(backend) == agentproto.BackendOpenCode {
		normalized, ok := control.NormalizeReasoningEffortForBackend(backend, effort)
		if !ok {
			return modelReasoningValidation{
				Support: modelReasoningUnsupported,
				Model:   model,
				Effort:  effort,
				Detail:  "推理强度建议使用 " + control.ReasoningEffortHintForBackend(backend) + "。",
			}
		}
		validation := s.checkModelReasoningSupport(inst, backend, model, normalized)
		if validation.Support == modelReasoningUnknown {
			validation.Support = modelReasoningUnsupported
			if strings.TrimSpace(validation.Detail) == "" {
				validation.Detail = "当前 OpenCode session 没有声明可用推理强度；请切换到启用了 reasoning variants 的 OpenCode profile 后再使用 /reasoning。"
			}
		}
		return validation
	}
	if normalizedBackend := agentproto.NormalizeBackend(backend); normalizedBackend == agentproto.BackendAntigravity || normalizedBackend == agentproto.BackendDeepSeek {
		normalized, ok := control.NormalizeReasoningEffortForBackend(backend, effort)
		if !ok {
			return modelReasoningValidation{
				Support: modelReasoningUnsupported,
				Model:   model,
				Effort:  effort,
				Detail:  "推理强度建议使用 " + control.ReasoningEffortHintForBackend(backend) + "。",
			}
		}
		validation := s.checkModelReasoningSupport(inst, backend, model, normalized)
		if validation.Support == modelReasoningUnsupported {
			return validation
		}
		if validation.Support == modelReasoningUnknown {
			validation.Effort = normalized
		}
		return validation
	}
	validation := s.checkModelReasoningSupport(inst, backend, model, effort)
	if validation.Support != modelReasoningUnknown {
		return validation
	}
	validation.Effort = effort
	return validation
}

func (s *Service) checkModelReasoningSupport(inst *state.InstanceRecord, backend agentproto.Backend, model, effort string) modelReasoningValidation {
	model = strings.TrimSpace(model)
	effort = normalizeModelReasoningEffort(effort)
	validation := modelReasoningValidation{
		Support: modelReasoningUnknown,
		Model:   model,
		Effort:  effort,
	}
	if model == "" || effort == "" {
		validation.Detail = "当前模型或推理强度为空，无法本地校验。"
		return validation
	}
	if modelReasoningCatalogUnavailable(inst) {
		validation.Detail = modelReasoningLookupStatusText(inst, backend, model)
		return validation
	}
	entry, found := modelCatalogEntryForModel(inst, model)
	if !found {
		validation.Detail = modelReasoningLookupStatusText(inst, backend, model)
		return validation
	}
	validation.DefaultEffort = normalizeModelReasoningEffort(entry.DefaultReasoningEffort)
	validation.SupportedEfforts = modelReasoningSupportedEfforts(entry)
	if len(validation.SupportedEfforts) == 0 {
		if antigravityModelHasNoSupportedEfforts(inst, backend, entry) {
			validation.Support = modelReasoningUnsupported
			validation.Detail = "当前模型不支持手动设置思考强度，请保持自动（或发送 /reasoning clear）。"
			return validation
		}
		validation.Detail = "当前模型没有声明可用推理强度，无法本地校验。"
		return validation
	}
	for _, supported := range validation.SupportedEfforts {
		if strings.EqualFold(supported, effort) {
			validation.Support = modelReasoningSupported
			validation.Effort = supported
			return validation
		}
	}
	validation.Support = modelReasoningUnsupported
	validation.Detail = "当前模型不支持这个推理强度。"
	return validation
}

func antigravityModelHasNoSupportedEfforts(inst *state.InstanceRecord, backend agentproto.Backend, entry agentproto.ModelCatalogEntry) bool {
	if agentproto.NormalizeBackend(backend) != agentproto.BackendAntigravity {
		return false
	}
	if modelReasoningCatalogUnavailable(inst) || len(modelReasoningSupportedEfforts(entry)) != 0 {
		return false
	}
	if entry.IsDefault {
		return true
	}
	for _, other := range inst.ModelCatalog.Entries {
		if len(modelReasoningSupportedEfforts(other)) > 0 {
			return true
		}
	}
	return false
}

func defaultCatalogModelEntry(inst *state.InstanceRecord) (agentproto.ModelCatalogEntry, bool) {
	if modelReasoningCatalogUnavailable(inst) {
		return agentproto.ModelCatalogEntry{}, false
	}
	for _, entry := range inst.ModelCatalog.Entries {
		model := strings.TrimSpace(entry.Model)
		if model == "" || entry.Hidden || !entry.IsDefault {
			continue
		}
		entry.Model = model
		entry.ID = strings.TrimSpace(entry.ID)
		return agentproto.CloneModelCatalogEntry(entry), true
	}
	return agentproto.ModelCatalogEntry{}, false
}

func modelCatalogEntryForModel(inst *state.InstanceRecord, model string) (agentproto.ModelCatalogEntry, bool) {
	model = strings.TrimSpace(model)
	if model == "" || inst == nil || inst.ModelCatalog == nil || len(inst.ModelCatalog.Entries) == 0 {
		return agentproto.ModelCatalogEntry{}, false
	}
	for _, entry := range inst.ModelCatalog.Entries {
		entryModel := strings.TrimSpace(entry.Model)
		entryID := strings.TrimSpace(entry.ID)
		if strings.EqualFold(entryModel, model) || (entryID != "" && strings.EqualFold(entryID, model)) {
			entry.Model = entryModel
			entry.ID = entryID
			return agentproto.CloneModelCatalogEntry(entry), true
		}
	}
	for _, entry := range inst.ModelCatalog.Entries {
		for _, candidate := range []string{strings.TrimSpace(entry.ID), strings.TrimSpace(entry.Model)} {
			if deepSeekTupleMatchesModelQuery(candidate, model) {
				entry.Model = strings.TrimSpace(entry.Model)
				entry.ID = strings.TrimSpace(entry.ID)
				return agentproto.CloneModelCatalogEntry(entry), true
			}
		}
	}
	return agentproto.ModelCatalogEntry{}, false
}

func deepSeekTupleMatchesModelQuery(tupleRaw, query string) bool {
	trimmed := strings.TrimSpace(tupleRaw)
	if !strings.HasPrefix(trimmed, "[") {
		return false
	}
	var tuple []string
	if err := json.Unmarshal([]byte(trimmed), &tuple); err != nil || len(tuple) != 2 {
		return false
	}
	provider := strings.TrimSpace(tuple[0])
	modelName := strings.TrimSpace(tuple[1])
	if modelName == "" {
		return false
	}
	if strings.EqualFold(modelName, query) {
		return true
	}
	return provider != "" && strings.EqualFold(provider+"/"+modelName, query)
}

func modelReasoningSupportedEfforts(entry agentproto.ModelCatalogEntry) []string {
	seen := map[string]bool{}
	efforts := make([]string, 0, len(entry.SupportedReasoningEfforts))
	for _, option := range entry.SupportedReasoningEfforts {
		effort := normalizeModelReasoningEffort(option.ReasoningEffort)
		if effort == "" || seen[effort] {
			continue
		}
		seen[effort] = true
		efforts = append(efforts, effort)
	}
	return efforts
}

func normalizeModelReasoningEffort(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func modelReasoningCatalogUnavailable(inst *state.InstanceRecord) bool {
	return inst == nil ||
		inst.ModelCatalog == nil ||
		inst.ModelCatalog.Unsupported ||
		strings.TrimSpace(inst.ModelCatalog.ErrorMessage) != "" ||
		len(inst.ModelCatalog.Entries) == 0
}

func modelCatalogIsComplete(inst *state.InstanceRecord) bool {
	return !modelReasoningCatalogUnavailable(inst) &&
		strings.TrimSpace(inst.ModelCatalog.NextCursor) == ""
}

func modelMissingFromCompleteCatalog(inst *state.InstanceRecord, model string) bool {
	model = strings.TrimSpace(model)
	if model == "" || !modelCatalogIsComplete(inst) {
		return false
	}
	_, found := modelCatalogEntryForModel(inst, model)
	return !found
}

func modelReasoningLookupStatusText(inst *state.InstanceRecord, backend agentproto.Backend, model string) string {
	if strings.TrimSpace(string(backend)) == "" && inst != nil {
		backend = state.EffectiveInstanceBackend(inst)
	}
	displayName := agentproto.BackendDisplayName(backend)
	if inst == nil {
		return "当前还没有接管 " + displayName + " 实例；卡片只提供自动，若确定底层支持，可手动发送 /reasoning <effort>。"
	}
	if inst.ModelCatalog == nil {
		return "正在后台刷新可用模型列表；刷新完成前卡片只提供自动，若确定底层支持，可手动发送 /reasoning <effort>。"
	}
	if inst.ModelCatalog.Unsupported {
		return "当前 " + displayName + " 实例暂不支持动态模型列表；无法本地校验模型支持的推理强度。"
	}
	if strings.TrimSpace(inst.ModelCatalog.ErrorMessage) != "" {
		return "模型列表刷新失败；无法本地校验模型支持的推理强度。"
	}
	if len(inst.ModelCatalog.Entries) == 0 {
		return "当前模型列表为空；无法本地校验模型支持的推理强度。"
	}
	if strings.TrimSpace(model) == "" {
		return "当前模型尚未明确；无法本地校验模型支持的推理强度。"
	}
	if strings.TrimSpace(inst.ModelCatalog.NextCursor) != "" {
		return "当前模型不在已加载的模型列表片段中；无法本地校验模型支持的推理强度。"
	}
	return "当前模型不在可用模型列表中；无法本地校验模型支持的推理强度。"
}

func modelCatalogOptionBaseLabel(entry agentproto.ModelCatalogEntry) string {
	label := strings.TrimSpace(entry.DisplayName)
	if label == "" {
		label = strings.TrimSpace(entry.Model)
	}
	return label
}

func (s *Service) maybeModelCatalogStatusText(surface *state.SurfaceConsoleRecord, inst *state.InstanceRecord, backend agentproto.Backend, truncated bool) (string, string) {
	if agentproto.NormalizeBackend(backend) == agentproto.BackendCodex {
		if profile, ok := s.surfaceCodexProfileSummary(surface); ok {
			if _, fixed := fixedCodexAPIProfileModel(profile); fixed {
				return "", ""
			}
		}
	}
	displayName := agentproto.BackendDisplayName(backend)
	if truncated {
		return "info", "模型列表较长，当前只显示前 50 个；没有出现在下拉里的模型仍可手动输入完整名称。"
	}
	catalogInst := s.modelCatalogInstanceForSurface(surface, inst, backend)
	if catalogInst == nil {
		return "info", "当前还没有接管 " + displayName + " 实例，暂时只能手动输入模型名。"
	}
	if catalogInst.ModelCatalog == nil {
		return "info", "正在后台刷新可用模型列表；刷新完成前可手动输入模型名。"
	}
	if catalogInst.ModelCatalog.Unsupported {
		return "info", "当前 " + displayName + " 实例暂不支持动态模型列表；请手动输入模型名。"
	}
	if strings.TrimSpace(catalogInst.ModelCatalog.ErrorMessage) != "" && len(catalogInst.ModelCatalog.Entries) == 0 {
		return "info", "模型列表刷新失败；请手动输入模型名。"
	}
	if len(catalogInst.ModelCatalog.Entries) == 0 {
		return "info", "当前模型列表为空；请手动输入模型名。"
	}
	return "", ""
}

func (s *Service) modelCatalogRefreshEvents(surface *state.SurfaceConsoleRecord) []eventcontract.Event {
	if surface == nil {
		return nil
	}
	inst := s.root.Instances[surface.AttachedInstanceID]
	if !state.InstanceSupportsModelCatalog(inst) {
		return nil
	}
	return []eventcontract.Event{{
		Kind:             eventcontract.KindAgentCommand,
		SurfaceSessionID: surface.SurfaceSessionID,
		Command: &agentproto.Command{
			Kind: agentproto.CommandModelList,
			ModelList: agentproto.ModelListCommand{
				IncludeHidden: false,
				Limit:         modelCatalogMenuOptionLimit,
			},
		},
	}}
}

func NonTurnAgentCommand(kind agentproto.CommandKind) bool {
	switch kind {
	case agentproto.CommandModelList,
		agentproto.CommandThreadPredictionRequest,
		agentproto.CommandThreadPredictionCancel,
		agentproto.CommandThreadSubscribe,
		agentproto.CommandThreadUnsubscribe:
		return true
	default:
		return false
	}
}
