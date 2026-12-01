package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/backendupgrade"
	codexupgraderuntime "github.com/kxn/codex-remote-feishu/internal/app/daemon/codexupgraderuntime"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	"github.com/kxn/codex-remote-feishu/internal/core/owneridentity"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	codexUpgradeOwnerFlowTTL              = 15 * time.Minute
	codexUpgradeOwnerFlowPrefix           = "codex-upgrade-owner-"
	upgradeOwnerActionConfirmKillExternal = "confirm_kill_external"
)

func isCodexUpgradeOwnerFlowID(flowID string) bool {
	return strings.HasPrefix(strings.TrimSpace(flowID), codexUpgradeOwnerFlowPrefix)
}

func normalizeOwnerFlowBackend(flow *codexupgraderuntime.OwnerCardFlowRecord) agentproto.Backend {
	if flow == nil || flow.Backend == "" {
		return agentproto.BackendCodex
	}
	return normalizeDaemonBackend(flow.Backend)
}

func ownerFlowDisplayName(flow *codexupgraderuntime.OwnerCardFlowRecord) string {
	return backendupgrade.DisplayName(normalizeOwnerFlowBackend(flow))
}

func ownerFlowCommandText(backend agentproto.Backend) string {
	switch normalizeDaemonBackend(backend) {
	case agentproto.BackendClaude:
		return "/upgrade claude"
	case agentproto.BackendOpenCode:
		return "/upgrade opencode"
	case agentproto.BackendAntigravity:
		return "/upgrade agy"
	case agentproto.BackendDeepSeek:
		return "/upgrade dsh"
	default:
		return "/upgrade codex"
	}
}

func (a *App) nextCodexUpgradeOwnerFlowIDLocked() string {
	a.codexUpgradeRuntime.NextFlowSeq++
	return fmt.Sprintf("%s%d", codexUpgradeOwnerFlowPrefix, a.codexUpgradeRuntime.NextFlowSeq)
}

func (a *App) pruneExpiredCodexUpgradeOwnerFlowsLocked(now time.Time) {
	if a == nil {
		return
	}
	for flowID, flow := range a.codexUpgradeRuntime.ActiveFlows {
		if flow == nil || (!flow.ExpiresAt.IsZero() && !flow.ExpiresAt.After(now)) {
			delete(a.codexUpgradeRuntime.ActiveFlows, flowID)
			if a.codexUpgradeRuntime.ActiveFlow == flow {
				a.codexUpgradeRuntime.ActiveFlow = nil
			}
		}
	}
	if flow := a.codexUpgradeRuntime.ActiveFlow; flow != nil {
		if !flow.ExpiresAt.IsZero() && !flow.ExpiresAt.After(now) {
			a.codexUpgradeRuntime.ActiveFlow = nil
		}
	}
}

func (a *App) activeCodexUpgradeOwnerFlowLocked() *codexupgraderuntime.OwnerCardFlowRecord {
	now := time.Now().UTC()
	a.pruneExpiredCodexUpgradeOwnerFlowsLocked(now)
	return a.codexUpgradeRuntime.ActiveFlow
}

func (a *App) activeCodexUpgradeOwnerFlowByIDLocked(flowID string) *codexupgraderuntime.OwnerCardFlowRecord {
	trimmedID := strings.TrimSpace(flowID)
	if trimmedID == "" {
		return a.activeCodexUpgradeOwnerFlowLocked()
	}
	now := time.Now().UTC()
	a.pruneExpiredCodexUpgradeOwnerFlowsLocked(now)
	if flow, ok := a.codexUpgradeRuntime.ActiveFlows[trimmedID]; ok && flow != nil {
		return flow
	}
	if flow := a.codexUpgradeRuntime.ActiveFlow; flow != nil && strings.TrimSpace(flow.FlowID) == trimmedID {
		return flow
	}
	return nil
}

func (a *App) newBackendUpgradeOwnerFlowLocked(backend agentproto.Backend, surfaceID, ownerUserID, messageID string) *codexupgraderuntime.OwnerCardFlowRecord {
	now := time.Now().UTC()
	a.pruneExpiredCodexUpgradeOwnerFlowsLocked(now)
	normalizedBackend := normalizeDaemonBackend(backend)
	trimmedSurfaceID := strings.TrimSpace(surfaceID)
	for flowID, existing := range a.codexUpgradeRuntime.ActiveFlows {
		if existing == nil || (strings.TrimSpace(existing.SurfaceSessionID) == trimmedSurfaceID && normalizeOwnerFlowBackend(existing) == normalizedBackend) {
			delete(a.codexUpgradeRuntime.ActiveFlows, flowID)
			if a.codexUpgradeRuntime.ActiveFlow == existing {
				a.codexUpgradeRuntime.ActiveFlow = nil
			}
		}
	}
	if active := a.codexUpgradeRuntime.ActiveFlow; active != nil && strings.TrimSpace(active.SurfaceSessionID) == trimmedSurfaceID && normalizeOwnerFlowBackend(active) == normalizedBackend {
		a.codexUpgradeRuntime.ActiveFlow = nil
	}
	flow := &codexupgraderuntime.OwnerCardFlowRecord{
		FlowID:           a.nextCodexUpgradeOwnerFlowIDLocked(),
		Backend:          normalizedBackend,
		SurfaceSessionID: trimmedSurfaceID,
		OwnerUserID:      strings.TrimSpace(ownerUserID),
		MessageID:        strings.TrimSpace(messageID),
		Stage:            codexupgraderuntime.OwnerFlowStageOpen,
		CreatedAt:        now,
		UpdatedAt:        now,
		ExpiresAt:        now.Add(codexUpgradeOwnerFlowTTL),
	}
	if a.codexUpgradeRuntime.ActiveFlows == nil {
		a.codexUpgradeRuntime.ActiveFlows = make(map[string]*codexupgraderuntime.OwnerCardFlowRecord)
	}
	a.codexUpgradeRuntime.ActiveFlows[flow.FlowID] = flow
	a.codexUpgradeRuntime.ActiveFlow = flow
	return flow
}

func (a *App) refreshCodexUpgradeOwnerFlowLocked(flow *codexupgraderuntime.OwnerCardFlowRecord, stage codexupgraderuntime.OwnerCardFlowStage) {
	if flow == nil {
		return
	}
	now := time.Now().UTC()
	flow.Stage = stage
	flow.UpdatedAt = now
	flow.ExpiresAt = now.Add(codexUpgradeOwnerFlowTTL)
}

func (a *App) clearCodexUpgradeOwnerFlowByIDLocked(flowID string) {
	trimmedID := strings.TrimSpace(flowID)
	if trimmedID != "" {
		delete(a.codexUpgradeRuntime.ActiveFlows, trimmedID)
	}
	if a.codexUpgradeRuntime.ActiveFlow != nil && (trimmedID == "" || strings.TrimSpace(a.codexUpgradeRuntime.ActiveFlow.FlowID) == trimmedID) {
		a.codexUpgradeRuntime.ActiveFlow = nil
	}
}

func (a *App) clearCodexUpgradeOwnerFlowLocked() {
	a.clearCodexUpgradeOwnerFlowByIDLocked("")
	a.codexUpgradeRuntime.ActiveFlows = nil
}

func (a *App) recordCodexUpgradeOwnerCardMessageLocked(trackingKey, messageID string) {
	flow := a.activeCodexUpgradeOwnerFlowByIDLocked(trackingKey)
	if flow == nil {
		return
	}
	if strings.TrimSpace(flow.FlowID) != strings.TrimSpace(trackingKey) {
		return
	}
	flow.MessageID = strings.TrimSpace(messageID)
}

func ownerCardExpiredEvent(surfaceID string, flow *codexupgraderuntime.OwnerCardFlowRecord) eventcontract.Event {
	name := "Codex"
	cmd := "/upgrade codex"
	if flow != nil {
		name = ownerFlowDisplayName(flow)
		cmd = ownerFlowCommandText(normalizeOwnerFlowBackend(flow))
	}
	return upgradeNoticeEvent(strings.TrimSpace(surfaceID), "codex_upgrade_owner_expired", fmt.Sprintf("这张 %s 升级卡片已失效，请重新发送 `%s`。", name, cmd))
}

func (a *App) requireCodexUpgradeOwnerFlowLocked(surfaceID, flowID, actorUserID string) (*codexupgraderuntime.OwnerCardFlowRecord, []eventcontract.Event) {
	flow := a.activeCodexUpgradeOwnerFlowByIDLocked(flowID)
	if flow == nil {
		return nil, []eventcontract.Event{ownerCardExpiredEvent(surfaceID, nil)}
	}
	verdict := owneridentity.VerifyOwnerCard(owneridentity.OwnerCardClaims{
		FlowID:           flow.FlowID,
		SurfaceSessionID: flow.SurfaceSessionID,
		OwnerUserID:      flow.OwnerUserID,
		ExpiresAt:        flow.ExpiresAt,
	}, surfaceID, flowID, actorUserID, a.service.SurfaceActorUserID(surfaceID), time.Now().UTC())
	switch verdict {
	case owneridentity.OwnerCardOK:
		return flow, nil
	case owneridentity.OwnerCardUnauthorized:
		return nil, []eventcontract.Event{upgradeNoticeEvent(strings.TrimSpace(surfaceID), "codex_upgrade_owner_unauthorized", fmt.Sprintf("这张 %s 升级卡片只允许发起者本人操作。", ownerFlowDisplayName(flow)))}
	default:
		return nil, []eventcontract.Event{ownerCardExpiredEvent(surfaceID, flow)}
	}
}

func (a *App) requireInternalCodexUpgradeOwnerFlowLocked(surfaceID, flowID string) (*codexupgraderuntime.OwnerCardFlowRecord, []eventcontract.Event) {
	flow := a.activeCodexUpgradeOwnerFlowByIDLocked(flowID)
	if flow == nil {
		return nil, []eventcontract.Event{ownerCardExpiredEvent(surfaceID, nil)}
	}
	verdict := owneridentity.VerifyOwnerCard(owneridentity.OwnerCardClaims{
		FlowID:           flow.FlowID,
		SurfaceSessionID: flow.SurfaceSessionID,
		OwnerUserID:      flow.OwnerUserID,
		ExpiresAt:        flow.ExpiresAt,
	}, surfaceID, flowID, flow.OwnerUserID, flow.OwnerUserID, time.Now().UTC())
	if verdict != owneridentity.OwnerCardOK {
		return nil, []eventcontract.Event{ownerCardExpiredEvent(surfaceID, flow)}
	}
	return flow, nil
}

func codexUpgradeOwnerButton(label, flowID, optionID, style string) control.CommandCatalogButton {
	return control.CommandCatalogButton{
		Label:         label,
		Kind:          control.CommandCatalogButtonCallbackAction,
		CallbackValue: frontstagecontract.ActionPayloadUpgradeOwnerFlow(flowID, optionID),
		Style:         style,
	}
}

func codexUpgradeOwnerFlowTrackingKey(flow *codexupgraderuntime.OwnerCardFlowRecord) string {
	if flow == nil {
		return ""
	}
	return ownerCardFlowTrackingKey(flow.FlowID, flow.MessageID)
}

func codexUpgradeOwnerFlowMessageID(flow *codexupgraderuntime.OwnerCardFlowRecord) string {
	if flow == nil {
		return ""
	}
	return ownerCardFlowMessageID(flow.MessageID)
}

func codexUpgradeOwnerCardEvent(surfaceID string, flow *codexupgraderuntime.OwnerCardFlowRecord, title, theme string, bodySections, noticeSections []control.FeishuCardTextSection, buttons []control.CommandCatalogButton, sealed bool) eventcontract.Event {
	return ownerCardPageEvent(surfaceID, codexUpgradeOwnerFlowMessageID(flow), codexUpgradeOwnerFlowTrackingKey(flow), title, theme, bodySections, noticeSections, buttons, sealed)
}

func codexUpgradeOwnerContextSections(flow *codexupgraderuntime.OwnerCardFlowRecord) []control.FeishuCardTextSection {
	if flow == nil {
		return nil
	}
	sections := make([]control.FeishuCardTextSection, 0, 3)
	if current := strings.TrimSpace(flow.CurrentVersion); current != "" {
		sections = append(sections, control.CommandCatalogTextSection("当前版本", current))
	}
	switch {
	case flow.Inspection.Strategy == backendupgrade.StrategyCLISelfUpdate && strings.TrimSpace(flow.Inspection.CommandSummary) != "":
		sections = append(sections, control.CommandCatalogTextSection("升级方式", flow.Inspection.CommandSummary))
	case flow.HasUpdate && strings.TrimSpace(flow.TargetVersion) != "":
		sections = append(sections, control.CommandCatalogTextSection("目标版本", strings.TrimSpace(flow.TargetVersion)))
	case flow.Checked && strings.TrimSpace(flow.LatestVersion) != "":
		sections = append(sections, control.CommandCatalogTextSection("最新版本", strings.TrimSpace(flow.LatestVersion)))
	}
	return sections
}

func codexUpgradeOwnerNoticeSections(lines ...string) []control.FeishuCardTextSection {
	return control.CommandCatalogSummarySections(lines...)
}

func backendUpgradeBusyNoticeLines(preflight backendUpgradePreflightResult) []string {
	if len(preflight.BlockedReasons) == 0 && len(preflight.BusyReasons) == 0 {
		return nil
	}
	lines := make([]string, 0, len(preflight.BlockedReasons)+2)
	if len(preflight.BlockedReasons) > 0 {
		for _, reason := range preflight.BlockedReasons {
			lines = append(lines, "• "+reason)
		}
	}
	lines = append(lines,
		"当前还有其他窗口或 AI Team 角色在运行，暂时不能开始升级。",
		"等所有相关会话空闲后，再点一次“再次检查”。",
	)
	return lines
}

func codexUpgradeOwnerReadyButtons(flow *codexupgraderuntime.OwnerCardFlowRecord) []control.CommandCatalogButton {
	if flow == nil {
		return nil
	}
	buttons := []control.CommandCatalogButton{}
	if flow.HasUpdate && flow.CanUpgrade {
		if len(flow.ExternalProcesses) > 0 {
			buttons = append(buttons,
				codexUpgradeOwnerButton("结束外部进程并升级", flow.FlowID, upgradeOwnerActionConfirmKillExternal, "primary"),
				codexUpgradeOwnerButton("仅升级（不结束外部进程）", flow.FlowID, upgradeOwnerActionConfirm, "default"),
			)
		} else {
			buttons = append(buttons, codexUpgradeOwnerButton("确认升级", flow.FlowID, upgradeOwnerActionConfirm, "primary"))
		}
	}
	label := "检查更新"
	if flow.Checked {
		label = "再次检查"
	}
	buttons = append(buttons, codexUpgradeOwnerButton(label, flow.FlowID, upgradeOwnerActionCheck, "default"))
	return buttons
}

func codexUpgradeOwnerOpenEvent(surfaceID string, flow *codexupgraderuntime.OwnerCardFlowRecord) eventcontract.Event {
	displayName := ownerFlowDisplayName(flow)
	openLines := []string{
		"这里不会自动检查更新。",
		"点击“检查更新”时，才会去确认最新版本与活动会话状态。",
	}
	if flow != nil && flow.Inspection.Strategy == backendupgrade.StrategyCLISelfUpdate {
		openLines = []string{
			fmt.Sprintf("点击“检查更新”将检查当前 %s 会话与外部进程，确认安全后可一键升级。", displayName),
		}
	}
	return codexUpgradeOwnerCardEvent(
		surfaceID,
		flow,
		fmt.Sprintf("%s 升级", displayName),
		"",
		codexUpgradeOwnerContextSections(flow),
		codexUpgradeOwnerNoticeSections(openLines...),
		codexUpgradeOwnerReadyButtons(flow),
		false,
	)
}

func codexUpgradeOwnerCheckingEvent(surfaceID string, flow *codexupgraderuntime.OwnerCardFlowRecord) eventcontract.Event {
	displayName := ownerFlowDisplayName(flow)
	return codexUpgradeOwnerCardEvent(
		surfaceID,
		flow,
		fmt.Sprintf("正在检查 %s 更新", displayName),
		"progress",
		codexUpgradeOwnerContextSections(flow),
		codexUpgradeOwnerNoticeSections("正在确认当前版本、运行中的会话与外部进程。"),
		nil,
		false,
	)
}

func codexUpgradeOwnerStableEvent(surfaceID string, flow *codexupgraderuntime.OwnerCardFlowRecord, extraLines ...string) eventcontract.Event {
	displayName := ownerFlowDisplayName(flow)
	title := fmt.Sprintf("%s 升级", displayName)
	theme := ""
	lines := make([]string, 0, len(extraLines)+6)
	for _, line := range extraLines {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	switch {
	case !flow.Checked:
		lines = append(lines, "这里不会自动检查更新。需要时可以继续点“检查更新”。")
	case !flow.HasUpdate:
		title = fmt.Sprintf("%s 已是最新版本", displayName)
		theme = "success"
		lines = append(lines, fmt.Sprintf("当前已经是最新版本 %s。", xutil.FirstNonEmpty(strings.TrimSpace(flow.CurrentVersion), strings.TrimSpace(flow.LatestVersion), "unknown")))
		lines = append(lines, "如果还想再确认一次，可以继续点“再次检查”。")
	case flow.CanUpgrade:
		title = "发现可升级版本"
		theme = "approval"
		if len(flow.ExternalProcesses) > 0 {
			lines = append(lines, fmt.Sprintf("检测到 %d 个同路径外部进程（确认无人使用后再选择一并结束）：", len(flow.ExternalProcesses)))
			lines = append(lines, formatExternalProcessPreviewLines(flow.ExternalProcesses, 4)...)
		} else {
			lines = append(lines, "未检测到占用会话，升级前会先停止空闲托管实例与预热槽。")
		}
		lines = append(lines, "确认升级前会再次校验是否仍然可以开始。")
	case flow.HasUpdate:
		title = "发现新版本，但暂时不能升级"
		if len(lines) == 0 {
			lines = append(lines,
				"当前还有其他窗口或 AI Team 角色在运行，暂时不能开始升级。",
				"等所有相关会话空闲后，再点一次“再次检查”。",
			)
		}
	default:
		lines = append(lines, "当前还不能开始升级。")
	}
	return codexUpgradeOwnerCardEvent(
		surfaceID,
		flow,
		title,
		theme,
		codexUpgradeOwnerContextSections(flow),
		codexUpgradeOwnerNoticeSections(lines...),
		codexUpgradeOwnerReadyButtons(flow),
		false,
	)
}

func codexUpgradeOwnerRunningEvent(surfaceID string, flow *codexupgraderuntime.OwnerCardFlowRecord) eventcontract.Event {
	displayName := ownerFlowDisplayName(flow)
	return codexUpgradeOwnerCardEvent(
		surfaceID,
		flow,
		fmt.Sprintf("正在升级 %s", displayName),
		"progress",
		codexUpgradeOwnerContextSections(flow),
		codexUpgradeOwnerNoticeSections(
			fmt.Sprintf("正在停止空闲进程并升级 %s。", displayName),
			"普通输入已暂停，完成后会自动恢复。",
		),
		nil,
		false,
	)
}

func codexUpgradeOwnerTerminalEvent(surfaceID string, flow *codexupgraderuntime.OwnerCardFlowRecord, title, theme string, extraLines ...string) eventcontract.Event {
	lines := make([]string, 0, len(extraLines))
	for _, line := range extraLines {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return codexUpgradeOwnerCardEvent(
		surfaceID,
		flow,
		title,
		theme,
		codexUpgradeOwnerContextSections(flow),
		codexUpgradeOwnerNoticeSections(lines...),
		nil,
		true,
	)
}

func (a *App) standaloneCodexUpgradeVisibleLocked() bool {
	return a.cachedUpgradeVisibleLocked(agentproto.BackendCodex)
}

func (a *App) openCodexUpgradeOwnerFlowLocked(command control.DaemonCommand) []eventcontract.Event {
	return a.openBackendUpgradeOwnerFlowLocked(command, agentproto.BackendCodex)
}

func (a *App) openBackendUpgradeOwnerFlowLocked(command control.DaemonCommand, backend agentproto.Backend) []eventcontract.Event {
	backend = normalizeDaemonBackend(backend)
	if a.isSelfUpgradeActiveLocked() {
		return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_blocked_by_self_upgrade", "当前正在执行系统自升级，暂时不能发起后台 CLI 升级。")}
	}
	if tx := a.codexUpgradeRuntime.Active; tx != nil {
		txDisplayName := backendupgrade.DisplayName(normalizeDaemonBackend(tx.Backend))
		if strings.TrimSpace(tx.InitiatorSurface) == strings.TrimSpace(command.SurfaceSessionID) {
			return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_running", fmt.Sprintf("当前 %s 升级已经在进行中，请查看现有升级卡片。", txDisplayName))}
		}
		return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_running", fmt.Sprintf("当前正在升级 %s。只有发起升级的窗口会继续显示进度。", txDisplayName))}
	}
	messageID := ""
	if command.FromCardAction {
		messageID = command.SourceMessageID
	}
	ownerUserID := xutil.FirstNonEmpty(strings.TrimSpace(command.ActorUserID), a.service.SurfaceActorUserID(command.SurfaceSessionID))
	displayName := backendupgrade.DisplayName(backend)

	if !a.hasInlineUpgradeInspectStubLocked() {
		flow := a.newBackendUpgradeOwnerFlowLocked(backend, command.SurfaceSessionID, ownerUserID, messageID)
		a.refreshCodexUpgradeOwnerFlowLocked(flow, codexupgraderuntime.OwnerFlowStageChecking)
		go a.finishBackendUpgradeOwnerOpen(flow.FlowID, backend, command.SurfaceSessionID)
		return []eventcontract.Event{codexUpgradeOwnerCardEvent(
			command.SurfaceSessionID,
			flow,
			fmt.Sprintf("正在检查 %s 环境", displayName),
			"progress",
			codexUpgradeOwnerContextSections(flow),
			codexUpgradeOwnerNoticeSections(fmt.Sprintf("正在确认本机 %s 安装路径与版本信息。", displayName)),
			nil,
			false,
		)}
	}

	ins, err := a.inspectBackendForUpgradeLocked(context.Background(), backend, false)
	if err != nil {
		return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_detect_failed", fmt.Sprintf("读取 %s 安装状态失败：%v", displayName, err))}
	}
	if !ins.Upgradeable {
		if ins.Strategy == backendupgrade.StrategyVSCodeBundle {
			return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_unavailable", "当前 Codex 不是可在这里升级的独立安装，因此不会显示这个升级入口。")}
		}
		return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_unavailable", xutil.FirstNonEmpty(ins.Problem, fmt.Sprintf("当前 %s 环境不支持在这里一键升级。", displayName)))}
	}
	flow := a.newBackendUpgradeOwnerFlowLocked(backend, command.SurfaceSessionID, ownerUserID, messageID)
	flow.Inspection = ins
	flow.CurrentVersion = ins.CurrentVersion
	return []eventcontract.Event{codexUpgradeOwnerOpenEvent(command.SurfaceSessionID, flow)}
}

func (a *App) finishBackendUpgradeOwnerOpen(flowID string, backend agentproto.Backend, surfaceID string) {
	ctx, cancel := context.WithTimeout(context.Background(), codexUpgradeCheckTimeout)
	defer cancel()

	ins, err := a.inspectBackendForUpgrade(ctx, backend, false)

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	flow, blocked := a.requireInternalCodexUpgradeOwnerFlowLocked(surfaceID, flowID)
	if blocked != nil {
		return
	}
	displayName := backendupgrade.DisplayName(backend)
	if err != nil {
		ev := codexUpgradeOwnerTerminalEvent(surfaceID, flow, fmt.Sprintf("%s 升级不可用", displayName), "error", fmt.Sprintf("读取 %s 安装状态失败：%v", displayName, err))
		a.clearCodexUpgradeOwnerFlowByIDLocked(flow.FlowID)
		a.handleUIEventsLocked(context.Background(), []eventcontract.Event{ev})
		return
	}
	if !ins.Upgradeable {
		reason := xutil.FirstNonEmpty(ins.Problem, fmt.Sprintf("当前 %s 环境不支持在这里一键升级。", displayName))
		if ins.Strategy == backendupgrade.StrategyVSCodeBundle {
			reason = "当前 Codex 不是可在这里升级的独立安装，因此不会显示这个升级入口。"
		}
		ev := codexUpgradeOwnerTerminalEvent(surfaceID, flow, fmt.Sprintf("%s 升级不可用", displayName), "error", reason)
		a.clearCodexUpgradeOwnerFlowByIDLocked(flow.FlowID)
		a.handleUIEventsLocked(context.Background(), []eventcontract.Event{ev})
		return
	}
	flow.Inspection = ins
	flow.CurrentVersion = ins.CurrentVersion
	a.refreshCodexUpgradeOwnerFlowLocked(flow, codexupgraderuntime.OwnerFlowStageOpen)
	a.handleUIEventsLocked(context.Background(), []eventcontract.Event{codexUpgradeOwnerOpenEvent(surfaceID, flow)})
}

func (a *App) startCodexUpgradeOwnerCheckLocked(command control.DaemonCommand) []eventcontract.Event {
	actorUserID := xutil.FirstNonEmpty(strings.TrimSpace(command.ActorUserID), a.service.SurfaceActorUserID(command.SurfaceSessionID))
	flow, blocked := a.requireCodexUpgradeOwnerFlowLocked(command.SurfaceSessionID, command.PickerID, actorUserID)
	if blocked != nil {
		return blocked
	}
	if a.isSelfUpgradeActiveLocked() {
		return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_blocked_by_self_upgrade", "当前正在执行系统自升级，暂时不能检查后台 CLI 升级。")}
	}
	if flow.Stage == codexupgraderuntime.OwnerFlowStageChecking || flow.Stage == codexupgraderuntime.OwnerFlowStageRunning {
		return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_check_busy", fmt.Sprintf("正在检查或升级 %s，请稍候。", ownerFlowDisplayName(flow)))}
	}
	if flow.Stage == codexupgraderuntime.OwnerFlowStageSucceeded || flow.Stage == codexupgraderuntime.OwnerFlowStageFailed {
		return []eventcontract.Event{ownerCardExpiredEvent(command.SurfaceSessionID, flow)}
	}
	a.refreshCodexUpgradeOwnerFlowLocked(flow, codexupgraderuntime.OwnerFlowStageChecking)
	backend := normalizeOwnerFlowBackend(flow)
	go a.runBackendUpgradeOwnerCheck(flow.FlowID, backend, command.SurfaceSessionID)
	return []eventcontract.Event{codexUpgradeOwnerCheckingEvent(command.SurfaceSessionID, flow)}
}

func (a *App) runBackendUpgradeOwnerCheck(flowID string, backend agentproto.Backend, surfaceID string) {
	ctx, cancel := context.WithTimeout(context.Background(), codexUpgradeCheckTimeout)
	defer cancel()

	preflight, err := a.preflightBackendUpgrade(ctx, backend, surfaceID, true)

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	var events []eventcontract.Event
	if err != nil {
		events = a.finishBackendUpgradeOwnerCheckLocked(surfaceID, flowID, backendUpgradePreflightResult{Backend: backend}, fmt.Sprintf("检查更新失败：%v", err))
	} else {
		events = a.finishBackendUpgradeOwnerCheckLocked(surfaceID, flowID, preflight, "")
	}
	if len(events) != 0 {
		a.handleUIEventsLocked(context.Background(), events)
	}
}

func (a *App) finishBackendUpgradeOwnerCheckLocked(surfaceID, flowID string, preflight backendUpgradePreflightResult, extraLine string) []eventcontract.Event {
	flow, blocked := a.requireInternalCodexUpgradeOwnerFlowLocked(surfaceID, flowID)
	if blocked != nil {
		return blocked
	}
	a.refreshCodexUpgradeOwnerFlowLocked(flow, codexupgraderuntime.OwnerFlowStageReady)
	flow.Inspection = preflight.Inspection
	if preflight.Upgradeable {
		flow.CurrentVersion = xutil.FirstNonEmpty(strings.TrimSpace(preflight.CurrentVersion), strings.TrimSpace(flow.CurrentVersion))
	}
	flow.LatestVersion = strings.TrimSpace(preflight.LatestVersion)
	flow.TargetVersion = strings.TrimSpace(preflight.TargetVersion)
	flow.Checked = preflight.Upgradeable
	flow.HasUpdate = preflight.HasUpdate
	flow.CanUpgrade = preflight.CanUpgrade
	flow.ExternalProcesses = append([]codexupgraderuntime.ExternalProcessInfo(nil), preflight.ExternalProcesses...)
	if !flow.Checked {
		flow.Stage = codexupgraderuntime.OwnerFlowStageOpen
	}
	lines := []string{}
	if strings.TrimSpace(extraLine) != "" {
		lines = append(lines, strings.TrimSpace(extraLine))
	}
	if strings.TrimSpace(preflight.Problem) != "" && (strings.TrimSpace(extraLine) == "" || !strings.Contains(extraLine, strings.TrimSpace(preflight.Problem))) {
		if preflight.Inspection.Strategy == backendupgrade.StrategyVSCodeBundle {
			lines = append(lines, "当前 Codex 由 VS Code bundle 提供，不走这里的独立升级流程。")
		} else if !preflight.Upgradeable {
			lines = append(lines, fmt.Sprintf("当前 %s 不支持这里升级：%s", ownerFlowDisplayName(flow), strings.TrimSpace(preflight.Problem)))
		} else {
			lines = append(lines, strings.TrimSpace(preflight.Problem))
		}
	} else if preflight.Inspection.Strategy == backendupgrade.StrategyVSCodeBundle {
		lines = append(lines, "当前 Codex 由 VS Code bundle 提供，不走这里的独立升级流程。")
	}
	if preflight.Inspection.Strategy == backendupgrade.StrategyVSCodeBundle || !preflight.Upgradeable {
		flow.Checked = false
		flow.HasUpdate = false
		flow.CanUpgrade = false
		flow.LatestVersion = ""
		flow.TargetVersion = ""
	}
	if flow.HasUpdate && !flow.CanUpgrade {
		lines = append(lines, backendUpgradeBusyNoticeLines(preflight)...)
	}
	return []eventcontract.Event{codexUpgradeOwnerStableEvent(surfaceID, flow, lines...)}
}

func (a *App) confirmBackendUpgradeOwnerFlowLocked(command control.DaemonCommand, killExternal bool) []eventcontract.Event {
	actorUserID := xutil.FirstNonEmpty(strings.TrimSpace(command.ActorUserID), a.service.SurfaceActorUserID(command.SurfaceSessionID))
	flow, blocked := a.requireCodexUpgradeOwnerFlowLocked(command.SurfaceSessionID, command.PickerID, actorUserID)
	if blocked != nil {
		return blocked
	}
	if a.isSelfUpgradeActiveLocked() {
		return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_blocked_by_self_upgrade", "当前正在执行系统自升级，暂时不能确认后台 CLI 升级。")}
	}
	if flow.Stage != codexupgraderuntime.OwnerFlowStageReady || !flow.Checked || !flow.HasUpdate || !flow.CanUpgrade {
		return []eventcontract.Event{upgradeNoticeEvent(command.SurfaceSessionID, "codex_upgrade_owner_invalid_stage", fmt.Sprintf("当前这张 %s 升级卡片还不在可确认状态，请先重新检查。", ownerFlowDisplayName(flow)))}
	}
	backend := normalizeOwnerFlowBackend(flow)
	flow.KillExternal = killExternal
	a.refreshCodexUpgradeOwnerFlowLocked(flow, codexupgraderuntime.OwnerFlowStageChecking)
	go a.runBackendUpgradeOwnerConfirm(flow.FlowID, backend, command.SurfaceSessionID, killExternal)
	return []eventcontract.Event{codexUpgradeOwnerCardEvent(
		command.SurfaceSessionID,
		flow,
		"正在确认升级条件",
		"progress",
		codexUpgradeOwnerContextSections(flow),
		codexUpgradeOwnerNoticeSections("正在做最后一次校验，确认版本和窗口状态都还允许开始升级。"),
		nil,
		false,
	)}
}

func (a *App) runBackendUpgradeOwnerConfirm(flowID string, backend agentproto.Backend, surfaceID string, killExternal bool) {
	a.mu.Lock()
	flow := a.activeCodexUpgradeOwnerFlowByIDLocked(flowID)
	targetVersion := ""
	actorUserID := ""
	var extTargets []relayruntime.ProcessTarget
	if flow != nil && strings.TrimSpace(flow.FlowID) == strings.TrimSpace(flowID) {
		targetVersion = flow.TargetVersion
		actorUserID = flow.OwnerUserID
		if killExternal {
			for _, proc := range flow.ExternalProcesses {
				extTargets = append(extTargets, relayruntime.ProcessTarget{
					PID:       proc.PID,
					StartTime: proc.StartTime,
				})
			}
		}
	}
	a.mu.Unlock()

	_, err := a.startBackendUpgrade(context.Background(), backendUpgradeStartRequest{
		Backend:          backend,
		SurfaceSessionID: surfaceID,
		ActorUserID:      actorUserID,
		KillExternal:     killExternal,
		ExternalTargets:  extTargets,
		ExpectedVersion:  targetVersion,
		OnComplete: func(snap codexupgraderuntime.TransactionSnapshot, runErr error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.shuttingDown {
				return
			}
			events := a.finishBackendUpgradeOwnerRunLocked(surfaceID, flowID, snap, runErr)
			if len(events) != 0 {
				a.handleUIEventsLocked(context.Background(), events)
			}
		},
	})

	if err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), codexUpgradeCheckTimeout)
		preflight, checkErr := a.preflightBackendUpgrade(ctx, backend, surfaceID, true)
		cancel()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.shuttingDown {
			return
		}
		var events []eventcontract.Event
		if checkErr != nil {
			events = a.finishBackendUpgradeOwnerCheckLocked(surfaceID, flowID, backendUpgradePreflightResult{Backend: backend}, fmt.Sprintf("确认升级失败：%v", err))
		} else {
			events = a.finishBackendUpgradeOwnerCheckLocked(surfaceID, flowID, preflight, fmt.Sprintf("确认升级失败：%v", err))
		}
		if len(events) != 0 {
			a.handleUIEventsLocked(context.Background(), events)
		}
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shuttingDown {
		return
	}
	flow = a.activeCodexUpgradeOwnerFlowByIDLocked(flowID)
	if flow == nil || strings.TrimSpace(flow.FlowID) != strings.TrimSpace(flowID) {
		return
	}
	if flow.Stage == codexupgraderuntime.OwnerFlowStageSucceeded || flow.Stage == codexupgraderuntime.OwnerFlowStageFailed || !a.isBackendUpgradeActiveLocked(backend) {
		return
	}
	a.refreshCodexUpgradeOwnerFlowLocked(flow, codexupgraderuntime.OwnerFlowStageRunning)
	a.handleUIEventsLocked(context.Background(), []eventcontract.Event{codexUpgradeOwnerRunningEvent(surfaceID, flow)})
}

func (a *App) finishBackendUpgradeOwnerRunLocked(surfaceID, flowID string, snap codexupgraderuntime.TransactionSnapshot, runErr error) []eventcontract.Event {
	flow, blocked := a.requireInternalCodexUpgradeOwnerFlowLocked(surfaceID, flowID)
	if blocked != nil {
		return blocked
	}
	displayName := ownerFlowDisplayName(flow)
	cmdText := ownerFlowCommandText(normalizeOwnerFlowBackend(flow))
	if runErr != nil {
		a.refreshCodexUpgradeOwnerFlowLocked(flow, codexupgraderuntime.OwnerFlowStageFailed)
		lines := []string{runErr.Error()}
		if strings.TrimSpace(snap.OutputTail) != "" {
			lines = append(lines, "日志摘要：\n"+strings.TrimSpace(snap.OutputTail))
		}
		lines = append(lines, fmt.Sprintf("需要时可以重新发送 `%s` 再检查一次。", cmdText))
		event := codexUpgradeOwnerTerminalEvent(
			surfaceID,
			flow,
			fmt.Sprintf("%s 升级失败", displayName),
			"error",
			lines...,
		)
		a.clearCodexUpgradeOwnerFlowByIDLocked(flow.FlowID)
		return []eventcontract.Event{event}
	}
	flow.CurrentVersion = xutil.FirstNonEmpty(strings.TrimSpace(snap.AfterVersion), strings.TrimSpace(flow.TargetVersion), strings.TrimSpace(flow.LatestVersion), strings.TrimSpace(flow.CurrentVersion))
	a.refreshCodexUpgradeOwnerFlowLocked(flow, codexupgraderuntime.OwnerFlowStageSucceeded)
	summary := fmt.Sprintf("已升级到 %s。", xutil.FirstNonEmpty(strings.TrimSpace(flow.CurrentVersion), "latest"))
	var details []string
	if snap.StoppedManagedCount > 0 {
		details = append(details, fmt.Sprintf("已停止托管实例 %d 个", snap.StoppedManagedCount))
	}
	if snap.StoppedTeamCount > 0 {
		details = append(details, fmt.Sprintf("已回收 Team 预热槽 %d 个", snap.StoppedTeamCount))
	}
	if snap.KilledExternalCount > 0 {
		details = append(details, fmt.Sprintf("已结束外部进程 %d 个", snap.KilledExternalCount))
	}
	lines := []string{summary}
	if len(details) > 0 {
		lines = append(lines, strings.Join(details, "，")+"。")
	}
	event := codexUpgradeOwnerTerminalEvent(
		surfaceID,
		flow,
		fmt.Sprintf("%s 升级完成", displayName),
		"success",
		lines...,
	)
	a.clearCodexUpgradeOwnerFlowByIDLocked(flow.FlowID)
	return []eventcontract.Event{event}
}

func (a *App) handleCodexUpgradeOwnerFlowCommandLocked(command control.DaemonCommand) []eventcontract.Event {
	switch strings.TrimSpace(command.OptionID) {
	case upgradeOwnerActionCheck:
		return a.startCodexUpgradeOwnerCheckLocked(command)
	case upgradeOwnerActionConfirm:
		return a.confirmBackendUpgradeOwnerFlowLocked(command, false)
	case upgradeOwnerActionConfirmKillExternal:
		return a.confirmBackendUpgradeOwnerFlowLocked(command, true)
	default:
		return nil
	}
}
