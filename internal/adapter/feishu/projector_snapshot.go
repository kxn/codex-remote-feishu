package feishu

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/cardkit"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	snapshotStatusTitleLimit   = 28
	snapshotStatusPreviewLimit = 24
)

func projectSnapshotElements(snapshot control.Snapshot, daemonBinary, currentDirectory string, worktree *gitWorktreeSummary) []map[string]any {
	return projectSnapshotElementsAt(snapshot, daemonBinary, currentDirectory, worktree, time.Now().UTC())
}

func projectSnapshotElementsAt(snapshot control.Snapshot, daemonBinary, currentDirectory string, worktree *gitWorktreeSummary, now time.Time) []map[string]any {
	return cardkit.AppendTextSections(nil, snapshotSectionsAt(snapshot, daemonBinary, currentDirectory, worktree, now))
}

func snapshotSections(snapshot control.Snapshot, daemonBinary, currentDirectory string, worktree *gitWorktreeSummary) []control.FeishuCardTextSection {
	return snapshotSectionsAt(snapshot, daemonBinary, currentDirectory, worktree, time.Now().UTC())
}

func snapshotSectionsAt(snapshot control.Snapshot, daemonBinary, currentDirectory string, worktree *gitWorktreeSummary, now time.Time) []control.FeishuCardTextSection {
	lines := []string{snapshotLine("当前模式", displaySnapshotMode(snapshot.ProductMode, snapshot.Backend))}
	if nodeLine := formatSnapshotNodeLine(snapshot); nodeLine != "" {
		lines = append(lines, snapshotLine("执行节点", nodeLine))
	}
	if profile := formatSnapshotClaudeProfile(snapshot); profile != "" {
		lines = append(lines, snapshotLine("Claude 配置", profile))
	}
	if label, value := formatSnapshotAccountQuota(snapshot.AccountQuota, now); value != "" {
		lines = append(lines, snapshotLine(label, value))
	}
	if planMode := snapshotPlanModeText(snapshot.NextPrompt, snapshot.Dispatch); planMode != "" {
		lines = append(lines, snapshotLine("Plan mode", planMode))
	}
	if observedAccessMode := snapshotObservedThreadAccessModeText(snapshot.NextPrompt); observedAccessMode != "" {
		lines = append(lines, snapshotLine("当前会话权限（最近观察）", observedAccessMode))
	}
	if observedPlanMode := snapshotObservedThreadPlanModeText(snapshot.NextPrompt); observedPlanMode != "" {
		lines = append(lines, snapshotLine("当前会话模式（最近观察）", observedPlanMode))
	}
	if daemonBinary = strings.TrimSpace(daemonBinary); daemonBinary != "" {
		lines = append(lines, snapshotLine("当前二进制", daemonBinary))
	}
	if currentDirectory = strings.TrimSpace(currentDirectory); currentDirectory != "" {
		if snapshotShowsDetachedRoomWorkspaceBinding(snapshot) {
			lines = append(lines, snapshotLine("群绑定目录", currentDirectory))
		} else {
			lines = append(lines, snapshotLine("当前目录", currentDirectory))
		}
	}
	if snapshot.Attachment.InstanceID == "" {
		lines = append(lines, snapshotLine("接管对象类型", "无"))
		lines = append(lines, snapshotLine("已接管", "无"))
		if snapshotShowsDetachedRoomWorkspaceBinding(snapshot) {
			lines = append(lines, snapshotLine("解除群绑定", "/workspace detach"))
		}
	} else {
		lines = append(lines, snapshotLine("接管对象类型", displayAttachmentObjectType(snapshot.Attachment.ObjectType)))
		lines = append(lines, snapshotLine("已接管", formatInstanceLabel(snapshot.Attachment.DisplayName, snapshot.Attachment.Source, snapshot.Attachment.Managed)))
		if snapshot.Attachment.Abandoning {
			lines = append(lines, snapshotLine("状态", "正在断开，等待当前 turn 收尾"))
		}
		switch {
		case snapshot.Attachment.SelectedThreadTitle != "":
			lines = append(lines, snapshotLine("当前输入目标", compactSnapshotStatusText(snapshot.Attachment.SelectedThreadTitle, snapshotStatusTitleLimit)))
		case snapshot.Attachment.SelectedThreadID != "":
			lines = append(lines, snapshotLine("当前输入目标", "未命名会话"))
		case snapshot.Attachment.RouteMode == "new_thread_ready":
			lines = append(lines, snapshotLine("当前输入目标", "新建会话（等待首条消息）"))
		default:
			lines = append(lines, snapshotLine("当前输入目标", "未选择会话"))
		}
		if first := strings.TrimSpace(snapshot.Attachment.SelectedThreadFirstUserMessage); first != "" {
			lines = append(lines, snapshotLine("会话起点", compactSnapshotStatusText(first, snapshotStatusPreviewLimit)))
		}
		if lastUser := strings.TrimSpace(snapshot.Attachment.SelectedThreadLastUserMessage); lastUser != "" {
			lines = append(lines, snapshotLine("最近用户", compactSnapshotStatusText(lastUser, snapshotStatusPreviewLimit)))
		}
		if age := strings.TrimSpace(snapshot.Attachment.SelectedThreadAgeText); age != "" && age != "时间未知" {
			lines = append(lines, snapshotLine("最近活跃", age))
		}
		if dispatch := snapshotDispatchText(snapshot.Dispatch); dispatch != "" {
			lines = append(lines, snapshotLine("执行状态", dispatch))
		}
		if gate := snapshotGateText(snapshot.Gate); gate != "" {
			lines = append(lines, snapshotLine("输入门禁", gate))
		}
		if snapshot.Attachment.PID > 0 {
			lines = append(lines, snapshotLine("实例 PID", fmt.Sprintf("%d", snapshot.Attachment.PID)))
		}
		lines = append(lines, snapshotLine("下条飞书消息", formatSnapshotEffectivePromptPlain(snapshot.NextPrompt)))
		if snapshotShouldShowPromptCWD(snapshotCurrentDirectory(snapshot), snapshot.NextPrompt.CWD) {
			lines = append(lines, snapshotLine("工作目录", strings.TrimSpace(snapshot.NextPrompt.CWD)))
		}
	}
	lines = append(lines, formatSnapshotGitFieldsPlain(worktree)...)
	if autoContinue := snapshotAutoContinueTextPlain(snapshot.AutoContinue); autoContinue != "" {
		lines = append(lines, snapshotLine("自动继续", autoContinue))
	}

	sections := []control.FeishuCardTextSection{{Lines: lines}}
	if permissionGaps := formatSnapshotPermissionGapsPlain(snapshot.PermissionGaps); len(permissionGaps) != 0 {
		sections = append(sections, control.FeishuCardTextSection{
			Label: "已知缺权限",
			Lines: permissionGaps,
		})
	}
	if headlessLines := pendingHeadlessSectionLines(snapshot.PendingHeadless); len(headlessLines) != 0 {
		sections = append(sections, control.FeishuCardTextSection{
			Label: "后台恢复中",
			Lines: headlessLines,
		})
	}
	return sections
}

func snapshotShowsDetachedRoomWorkspaceBinding(snapshot control.Snapshot) bool {
	return strings.TrimSpace(snapshot.RoomWorkspaceKey) != "" &&
		strings.TrimSpace(snapshot.Attachment.InstanceID) == "" &&
		strings.TrimSpace(snapshot.PendingHeadless.InstanceID) == ""
}

func (p *Projector) projectSnapshotElements(snapshot control.Snapshot) []map[string]any {
	daemonBinary := ""
	if p != nil {
		daemonBinary = p.snapshotBinary
	}
	var worktree *gitWorktreeSummary
	if p != nil && p.readGitWorktree != nil {
		if cwd := snapshotGitProbeCWD(snapshot); cwd != "" {
			worktree = p.readGitWorktree(cwd)
		}
	}
	return projectSnapshotElementsAt(snapshot, daemonBinary, formatSnapshotCurrentDirectoryPlain(snapshotCurrentDirectory(snapshot), gitBranchFromWorktree(worktree)), worktree, p.nowTime())
}

func formatSnapshotAccountQuota(quota *agentproto.AccountQuotaSnapshot, now time.Time) (string, string) {
	pruned := agentproto.PruneExpiredAccountQuotaWindows(quota, now)
	if pruned == nil || !pruned.HasDisplayableQuota() {
		return "", ""
	}
	nowUTC := now.UTC()
	if now.IsZero() {
		nowUTC = time.Now().UTC()
	}

	label := "套餐余量"
	if planLabel := formatAccountQuotaPlanLabel(pruned.PlanType); planLabel != "" {
		label = "套餐余量（" + planLabel + "）"
	}

	groupParts := make([]string, 0, len(pruned.Groups))
	for _, grp := range pruned.Groups {
		winParts := make([]string, 0, len(grp.Windows))
		for _, win := range grp.Windows {
			formatted := formatAccountQuotaWindow(win, nowUTC)
			if formatted != "" {
				winParts = append(winParts, formatted)
			}
		}
		if len(winParts) == 0 {
			continue
		}
		if name := strings.TrimSpace(grp.Name); name != "" {
			groupParts = append(groupParts, name+" "+strings.Join(winParts, " / "))
		} else {
			groupParts = append(groupParts, strings.Join(winParts, " · "))
		}
	}

	body := strings.Join(groupParts, "；")
	if credits := strings.TrimSpace(pruned.CreditsText); credits != "" {
		if body != "" {
			body += " · " + credits
		} else {
			body = credits
		}
	}
	if body == "" {
		return "", ""
	}
	return label, body
}

func formatAccountQuotaPlanLabel(planType string) string {
	trimmed := strings.TrimSpace(planType)
	if trimmed == "" || strings.EqualFold(trimmed, "unknown") {
		return ""
	}
	switch strings.ToLower(trimmed) {
	case "plus":
		return "Plus"
	case "pro":
		return "Pro"
	case "max":
		return "Max"
	case "team":
		return "Team"
	case "prolite":
		return "Pro Lite"
	case "promax":
		return "Pro Max"
	case "business":
		return "Business"
	case "enterprise":
		return "Enterprise"
	case "free":
		return "Free"
	default:
		runes := []rune(trimmed)
		return strings.ToUpper(string(runes[:1])) + string(runes[1:])
	}
}

func formatAccountQuotaWindow(win agentproto.AccountQuotaWindow, now time.Time) string {
	label := strings.TrimSpace(win.Label)
	if label == "" {
		label = strings.TrimSpace(win.ID)
	}
	var base string
	switch {
	case win.RemainingPercent != nil:
		pct := int(math.Round(*win.RemainingPercent))
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		if label != "" {
			base = fmt.Sprintf("%s 剩 %d%%", label, pct)
		} else {
			base = fmt.Sprintf("剩 %d%%", pct)
		}
	case strings.EqualFold(strings.TrimSpace(win.Status), "rejected"):
		if label != "" {
			base = fmt.Sprintf("%s 已达上限", label)
		} else {
			base = "已达上限"
		}
	default:
		return ""
	}
	if win.ResetsAt != nil && win.ResetsAt.After(now) {
		base += "（" + formatQuotaResetCountdown(*win.ResetsAt, now) + "后重置）"
	}
	return base
}

func formatQuotaResetCountdown(resetAt, now time.Time) string {
	d := resetAt.UTC().Sub(now.UTC())
	if d < time.Minute {
		return "<1m"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	if d < 24*time.Hour {
		h := int(d / time.Hour)
		m := int((d % time.Hour) / time.Minute)
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh%dm", h, m)
	}
	days := int(d / (24 * time.Hour))
	hours := int((d % (24 * time.Hour)) / time.Hour)
	if hours == 0 {
		return fmt.Sprintf("%d天", days)
	}
	return fmt.Sprintf("%d天%dh", days, hours)
}

func formatSnapshotGitFieldsPlain(worktree *gitWorktreeSummary) []string {
	if worktree == nil {
		return nil
	}
	lines := make([]string, 0, 1)
	if status := formatSnapshotGitWorktreeStatusPlain(worktree); status != "" {
		lines = append(lines, snapshotLine("Git 工作区", status))
	}
	return lines
}

func snapshotGitProbeCWD(snapshot control.Snapshot) string {
	if nodeID := state.NormalizeBotNodeID(snapshot.NodeID); nodeID != "" && nodeID != "node:local" {
		return ""
	}
	if _, _, isRemote := state.ParseRemoteWorkspaceKey(snapshot.WorkspaceKey); isRemote {
		return ""
	}
	if _, _, isRemote := state.ParseRemoteWorkspaceKey(snapshot.PendingHeadless.ThreadCWD); isRemote {
		return ""
	}
	if cwd := strings.TrimSpace(snapshotCurrentDirectory(snapshot)); cwd != "" && filepath.IsAbs(cwd) {
		return cwd
	}
	if cwd := strings.TrimSpace(snapshotCurrentDirectory(snapshot)); strings.HasPrefix(cwd, "/") {
		return cwd
	}
	return ""
}

func formatSnapshotNodeLine(snapshot control.Snapshot) string {
	nodeID := state.NormalizeBotNodeID(snapshot.NodeID)
	if nodeID == "" {
		return ""
	}
	label := xutil.FirstNonEmpty(strings.TrimSpace(snapshot.NodeDisplayName), nodeID)
	if label != nodeID {
		label = fmt.Sprintf("%s (%s)", label, nodeID)
	}
	stateText := "在线"
	if !snapshot.NodeOnline {
		stateText = "离线"
	}
	parts := []string{label, stateText}
	if state.NormalizeBotNodeLockMode(snapshot.NodeLockMode) == state.BotNodeLockModePinned {
		parts = append(parts, "已锁定")
	}
	compat := strings.ToLower(strings.TrimSpace(snapshot.NodeCompatibility))
	if compat == "incompatible" || compat == "maintenance_upgrade_only" {
		parts = append(parts, "版本不兼容（请升级节点）")
	}
	return strings.Join(parts, " · ")
}

func snapshotCurrentDirectory(snapshot control.Snapshot) string {
	return xutil.FirstNonEmpty(
		strings.TrimSpace(snapshot.NextPrompt.CWD),
		strings.TrimSpace(snapshot.PendingHeadless.ThreadCWD),
		strings.TrimSpace(snapshot.WorkspaceKey),
	)
}

func gitBranchFromWorktree(worktree *gitWorktreeSummary) string {
	if worktree == nil {
		return ""
	}
	return strings.TrimSpace(worktree.Branch)
}

func formatSnapshotCurrentDirectoryPlain(path, gitBranch string) string {
	path = strings.TrimSpace(path)
	gitBranch = strings.TrimSpace(gitBranch)
	switch {
	case path != "" && gitBranch != "":
		return path + " · Git " + gitBranch
	case path != "":
		return path
	case gitBranch != "":
		return "Git " + gitBranch
	default:
		return ""
	}
}

func snapshotLine(label, value string) string {
	label = strings.TrimSpace(label)
	value = strings.TrimSpace(value)
	if label == "" {
		return value
	}
	if value == "" {
		return label + "："
	}
	return label + "：" + value
}

func compactSnapshotStatusText(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if text == "" || limit <= 0 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

func displaySnapshotMode(mode string, backend agentproto.Backend) string {
	_ = mode
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendClaude:
		return string(agentproto.BackendClaude)
	case agentproto.BackendOpenCode:
		return string(agentproto.BackendOpenCode)
	case agentproto.BackendAntigravity:
		return string(agentproto.BackendAntigravity)
	case agentproto.BackendDeepSeek:
		return string(agentproto.BackendDeepSeek)
	default:
		return string(agentproto.BackendCodex)
	}
}

func displaySnapshotValue(value string) string {
	if strings.TrimSpace(value) == "" {
		return "未知"
	}
	return value
}

func formatSnapshotClaudeProfile(snapshot control.Snapshot) string {
	if snapshot.Backend != agentproto.BackendClaude {
		return ""
	}
	name := strings.TrimSpace(snapshot.ClaudeProfileName)
	id := strings.TrimSpace(snapshot.ClaudeProfileID)
	switch {
	case name != "" && id != "" && !strings.EqualFold(name, id):
		return name + "（" + id + "）"
	case name != "":
		return name
	default:
		return id
	}
}

func displaySnapshotAccessMode(value string) string {
	if strings.TrimSpace(value) == "" {
		return "未知"
	}
	return agentproto.DisplayAccessModeShort(value)
}

func formatSnapshotEffectivePromptPlain(summary control.PromptRouteSummary) string {
	if summary.UsesLocalRequestedOverrides {
		return formatSnapshotLocalRequestedPromptPlain(summary)
	}
	return strings.Join([]string{
		"Plan " + displaySnapshotPlanMode(summary.EffectivePlanMode),
		"模型 " + displaySnapshotValue(summary.EffectiveModel),
		"推理 " + displaySnapshotValue(summary.EffectiveReasoningEffort),
		"权限 " + displaySnapshotAccessMode(summary.EffectiveAccessMode),
	}, "，")
}

func formatSnapshotLocalRequestedPromptPlain(summary control.PromptRouteSummary) string {
	parts := []string{
		snapshotOverridePart("模型", summary.OverrideModel, displaySnapshotValue),
		snapshotOverridePart("推理", summary.OverrideReasoningEffort, displaySnapshotValue),
		snapshotOverridePart("权限", summary.OverrideAccessMode, displaySnapshotAccessMode),
	}
	if summary.PlanModeOverrideSet {
		parts = append(parts, "Plan "+displaySnapshotPlanMode(summary.OverridePlanMode))
	} else {
		parts = append(parts, "Plan 不覆盖")
	}
	return strings.Join(parts, "，") + "（未覆盖的项目跟随 VS Code 当前状态）"
}

func snapshotOverridePart(label, value string, format func(string) string) string {
	if strings.TrimSpace(value) == "" {
		return label + " 不覆盖"
	}
	return label + " " + format(value)
}

func displaySnapshotPlanMode(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), "on") {
		return "开启"
	}
	return "关闭"
}

func snapshotPlanModeText(summary control.PromptRouteSummary, dispatch control.DispatchSummary) string {
	if summary.UsesLocalRequestedOverrides {
		if !summary.PlanModeOverrideSet {
			return "跟随 VS Code 当前状态"
		}
		return "飞书覆盖：" + displaySnapshotPlanMode(summary.OverridePlanMode)
	}
	mode := displaySnapshotPlanMode(summary.EffectivePlanMode)
	if strings.EqualFold(strings.TrimSpace(summary.EffectivePlanMode), "on") &&
		(strings.TrimSpace(dispatch.ActiveItemStatus) != "" || dispatch.QueuedCount > 0) {
		return mode + "（当前执行中的这一轮不受影响）"
	}
	return mode
}

func snapshotObservedThreadPlanModeText(summary control.PromptRouteSummary) string {
	if strings.TrimSpace(summary.ObservedThreadPlanMode) == "" {
		return ""
	}
	return displaySnapshotPlanMode(summary.ObservedThreadPlanMode)
}

func snapshotObservedThreadAccessModeText(summary control.PromptRouteSummary) string {
	return control.ObservedThreadAccessDisplay(summary)
}

func snapshotShouldShowPromptCWD(workspaceKey, cwd string) bool {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return false
	}
	workspaceKey = strings.TrimSpace(workspaceKey)
	if workspaceKey == "" {
		return true
	}
	return state.NormalizeWorkspaceKey(workspaceKey) != state.NormalizeWorkspaceKey(cwd)
}

func snapshotGateText(summary control.GateSummary) string {
	switch summary.Kind {
	case "request_capture":
		return "正在等待一条文字处理意见；下一条文本不会发到当前会话"
	case "pending_request":
		countText := "有 1 个待处理请求"
		if summary.PendingRequestCount > 1 {
			countText = fmt.Sprintf("有 %d 个待处理请求", summary.PendingRequestCount)
		}
		switch strings.TrimSpace(summary.PendingRequestLifecycle) {
		case "submitting":
			switch strings.TrimSpace(summary.PendingRequestVisibility) {
			case "pending_visibility":
				return countText + "；当前确认正在提交，卡片也还在显示到前台，普通文本和图片会先被拦住"
			case "delivery_degraded":
				return countText + "；当前确认正在提交，但卡片尚未成功送达前台，普通文本和图片会先被拦住"
			default:
				return countText + "；当前确认正在提交给本地后端，普通文本和图片会先被拦住"
			}
		case "awaiting_backend_consume":
			switch strings.TrimSpace(summary.PendingRequestVisibility) {
			case "pending_visibility":
				return countText + "；当前确认已提交，卡片仍在显示到前台，普通文本和图片会先被拦住"
			case "delivery_degraded":
				return countText + "；当前确认已提交，但卡片尚未成功送达前台，普通文本和图片会先被拦住"
			default:
				return countText + "；当前确认已提交，正在等待本地后端继续处理，普通文本和图片会先被拦住"
			}
		}
		switch strings.TrimSpace(summary.PendingRequestVisibility) {
		case "pending_visibility":
			return countText + "；当前确认卡正在显示到前台，普通文本和图片会先被拦住"
		case "delivery_degraded":
			return countText + "；当前确认卡尚未成功送达前台，普通文本和图片会先被拦住"
		}
		return countText + "；普通文本和图片会先被拦住"
	default:
		return ""
	}
}

func snapshotAutoContinueTextPlain(summary control.AutoContinueSummary) string {
	if !summary.Enabled {
		return "关闭"
	}
	parts := []string{"开启"}
	switch summary.State {
	case "":
		parts = append(parts, "空闲")
	case "scheduled":
		if summary.AttemptCount > 0 {
			parts = append(parts, fmt.Sprintf("等待第 %d 次自动继续", summary.AttemptCount))
		} else {
			parts = append(parts, "等待自动继续")
		}
	case "running":
		if summary.AttemptCount > 0 {
			parts = append(parts, fmt.Sprintf("第 %d 次自动继续进行中", summary.AttemptCount))
		} else {
			parts = append(parts, "自动继续进行中")
		}
	case "failed":
		parts = append(parts, "本轮已停止")
	case "cancelled":
		parts = append(parts, "当前已停止")
	case "completed":
		parts = append(parts, "本轮已完成")
	default:
		parts = append(parts, summary.State)
	}
	if summary.ConsecutiveDryFailureCount > 0 {
		parts = append(parts, fmt.Sprintf("连续空失败 %d 次", summary.ConsecutiveDryFailureCount))
	}
	if !summary.PendingDueAt.IsZero() {
		parts = append(parts, "计划于 "+summary.PendingDueAt.Format("2006-01-02 15:04:05 MST"))
	}
	return strings.Join(parts, "，")
}

func snapshotDispatchText(summary control.DispatchSummary) string {
	if !summary.InstanceOnline && summary.DispatchMode == "" && summary.ActiveItemStatus == "" && summary.QueuedCount == 0 {
		return ""
	}
	if !summary.InstanceOnline {
		if summary.QueuedCount > 0 {
			return fmt.Sprintf("实例离线，已保留接管关系；%d 条排队消息会在恢复后继续", summary.QueuedCount)
		}
		return "实例离线，已保留接管关系，等待恢复"
	}
	switch summary.DispatchMode {
	case "paused_for_local":
		if summary.QueuedCount > 0 {
			return fmt.Sprintf("本地 VS Code 占用中；%d 条飞书消息继续排队", summary.QueuedCount)
		}
		return "本地 VS Code 占用中；新的飞书消息会先排队"
	case "handoff_wait":
		if summary.QueuedCount > 0 {
			return fmt.Sprintf("等待本地 turn handoff；%d 条排队消息稍后继续派发", summary.QueuedCount)
		}
		return "等待本地 turn handoff；稍后自动恢复远端派发"
	}
	switch summary.ActiveItemStatus {
	case "running":
		if summary.QueuedCount > 0 {
			return fmt.Sprintf("当前 1 条执行中，另有 %d 条排队", summary.QueuedCount)
		}
		return "当前 1 条执行中"
	case "dispatching":
		if summary.QueuedCount > 0 {
			return fmt.Sprintf("当前 1 条派发中，另有 %d 条排队", summary.QueuedCount)
		}
		return "当前 1 条派发中"
	}
	if summary.QueuedCount > 0 {
		return fmt.Sprintf("当前 %d 条排队", summary.QueuedCount)
	}
	return "空闲"
}

func displayAttachmentObjectType(value string) string {
	switch strings.TrimSpace(value) {
	case "workspace":
		return "工作区"
	case "vscode_instance":
		return "VS Code 实例"
	case "headless_instance":
		return "headless 实例"
	case "instance":
		return "实例"
	default:
		return "未知"
	}
}

func formatInstanceLabel(displayName, source string, managed bool) string {
	label := strings.TrimSpace(displayName)
	if label == "" {
		label = "未知实例"
	}
	if state.IsInstanceSource(source, state.InstanceSourceHeadless) {
		_ = managed
		return label
	}
	return label
}

func formatSnapshotPermissionGapsPlain(gaps []control.PermissionGapSummary) []string {
	if len(gaps) == 0 {
		return nil
	}
	lines := make([]string, 0, len(gaps)*2)
	for _, gap := range gaps {
		scope := strings.TrimSpace(gap.Scope)
		if scope == "" {
			continue
		}
		line := scope
		if source := strings.TrimSpace(gap.SourceAPI); source != "" {
			line += " · 来源 " + source
		}
		if !gap.LastSeenAt.IsZero() {
			line += " · 最近命中 " + gap.LastSeenAt.Format("2006-01-02 15:04:05 MST")
		}
		lines = append(lines, line)
		if url := strings.TrimSpace(gap.ApplyURL); url != "" {
			lines = append(lines, "申请链接："+url)
		}
	}
	return lines
}

func formatSnapshotGitWorktreeStatusPlain(summary *gitWorktreeSummary) string {
	if summary == nil {
		return ""
	}
	if !summary.Dirty {
		return "干净"
	}
	parts := []string{"有改动"}
	if summary.ModifiedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d修改", summary.ModifiedCount))
	}
	if summary.UntrackedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d未跟踪", summary.UntrackedCount))
	}
	return strings.Join(parts, " ")
}

func pendingHeadlessSectionLines(summary control.PendingHeadlessSummary) []string {
	lines := []string{}
	if title := strings.TrimSpace(summary.ThreadTitle); title != "" {
		lines = append(lines, snapshotLine("目标会话", compactSnapshotStatusText(title, snapshotStatusTitleLimit)))
	}
	if cwd := strings.TrimSpace(summary.ThreadCWD); cwd != "" {
		lines = append(lines, snapshotLine("启动目录", cwd))
	}
	if summary.PID > 0 {
		lines = append(lines, snapshotLine("进程 PID", fmt.Sprintf("%d", summary.PID)))
	}
	if !summary.ExpiresAt.IsZero() {
		lines = append(lines, snapshotLine("启动超时", summary.ExpiresAt.Format("2006-01-02 15:04:05 MST")))
	}
	return lines
}

func noticeThemeKey(notice control.Notice) string {
	key := strings.ToLower(strings.TrimSpace(notice.ThemeKey))
	switch {
	case key == cardThemeError || strings.Contains(key, "error") || strings.Contains(key, "fail"):
		return cardThemeError
	case key == cardThemeSuccess || key == "normal" || key == "ok":
		return cardThemeSuccess
	case key == cardThemeApproval || strings.Contains(key, "approval"):
		return cardThemeApproval
	case key == cardThemeFinal:
		return cardThemeFinal
	}

	title := strings.TrimSpace(notice.Title)
	code := strings.ToLower(strings.TrimSpace(notice.Code))
	text := strings.TrimSpace(notice.Text)
	if containsAny(title, "错误", "失败", "无法", "拒绝", "离线", "过期", "失效") ||
		containsAny(code, "error", "failed", "rejected", "offline", "expired", "invalid") ||
		containsAny(text, "链路错误", "创建失败", "连接失败") {
		return cardThemeError
	}
	if strings.HasPrefix(title, "已") ||
		containsAny(title, "成功", "就绪", "完成") ||
		containsAny(code, "attached", "detached", "follow", "cleared", "requested") ||
		strings.HasPrefix(text, "已") {
		return cardThemeSuccess
	}
	return cardThemeInfo
}

func containsAny(value string, parts ...string) bool {
	for _, part := range parts {
		if strings.Contains(value, part) {
			return true
		}
	}
	return false
}
