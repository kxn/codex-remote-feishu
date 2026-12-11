package team

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/workspacestatus"
)

const (
	resumedTaskDescMaxRunes = 300
	promptMemoryMaxEntries  = 20
	promptMemoryEntryRunes  = 400
	promptMemoryTotalRunes  = 4000
)

type RunPromptOptions struct {
	StandingPrompt          string
	StandingRefreshPrompt   string
	StartupDynamicSections  string
	IncludeStandingInPrompt bool
	IsResumedSession        bool
	Roster                  []RosterMemberInfo
	TeamHomeDir             string
	StartupMemory           string
	WakeBriefing            string
	WorkroomMessages        []TeamMessage
	WorktreePath            string
	GitBranch               string
}

func BuildRunPromptWithOptions(ctx context.Context, store *Store, project Project, role Role, task *Task, msg InboxMessage, opts RunPromptOptions) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var b strings.Builder

	if opts.IncludeStandingInPrompt && strings.TrimSpace(opts.StandingPrompt) != "" {
		fmt.Fprintf(&b, "<standing-instructions>\n%s\n</standing-instructions>\n\n", strings.TrimSpace(opts.StandingPrompt))
	} else if refresh := strings.TrimSpace(opts.StandingRefreshPrompt); refresh != "" {
		fmt.Fprintf(&b, "<standing-instructions-update>\n以下常驻协作守则/同事花名册自本会话启动后已更新，请以本最新版为准（历史对话缓存仍有效）：\n\n%s\n</standing-instructions-update>\n\n", refresh)
	}

	if notice := workspacestatus.Read(opts.WorktreePath); notice != "" {
		b.WriteString(notice + "\n\n")
	}
	isolated := isIsolatedFromMainWorkspace(project.WorkspaceRoot, opts.WorktreePath)
	if !isolated && strings.TrimSpace(opts.GitBranch) != "" && NormalizeNodeID(role.NodeID) != LocalNodeID {
		isolated = true
	}

	if opts.IsResumedSession {
		if briefing := strings.TrimSpace(opts.WakeBriefing); briefing != "" {
			fmt.Fprintf(&b, "%s\n\n", briefing)
		}
		if isolated && (strings.TrimSpace(opts.WorktreePath) != "" || strings.TrimSpace(opts.GitBranch) != "") {
			b.WriteString("- 当前隔离工作区:")
			if ws := strings.TrimSpace(opts.WorktreePath); ws != "" {
				fmt.Fprintf(&b, " `%s`", ws)
			}
			if branch := strings.TrimSpace(opts.GitBranch); branch != "" {
				fmt.Fprintf(&b, " (分支 `%s`)", branch)
			}
			b.WriteString("\n\n")
		}
		appendPromptTaskSection(&b, task, opts, true)
		appendPromptTriggerSection(&b, msg)
		return b.String(), nil
	}

	fmt.Fprintf(&b, "# AI 团队协作唤醒简报\n\n")
	fmt.Fprintf(&b, "## 你的身份\n")
	fmt.Fprintf(&b, "- Role ID: `%s`\n", role.ID)
	fmt.Fprintf(&b, "- 名称: %s (Leader: %t)\n", role.Name, role.IsLeader)
	if resp := strings.TrimSpace(role.Responsibilities); resp != "" {
		fmt.Fprintf(&b, "- 职责: %s\n", resp)
	}
	if strings.TrimSpace(opts.TeamHomeDir) != "" {
		fmt.Fprintf(&b, "- TEAM_HOME: `%s`\n", opts.TeamHomeDir)
	}
	if memIdx := strings.TrimSpace(opts.StartupMemory); memIdx != "" {
		fmt.Fprintf(&b, "\n%s\n", memIdx)
	}
	if briefing := strings.TrimSpace(opts.WakeBriefing); briefing != "" {
		fmt.Fprintf(&b, "\n%s\n", briefing)
	}

	fmt.Fprintf(&b, "\n## 当前项目\n")
	fmt.Fprintf(&b, "- Project ID: `%s`\n", project.ID)
	fmt.Fprintf(&b, "- 项目名称: %s\n", project.Name)
	fmt.Fprintf(&b, "- 参与模式: %s\n", project.ParticipationMode)
	if role.IsLeader {
		if ws := strings.TrimSpace(project.WorkspaceRoot); ws != "" && NormalizeNodeID(role.NodeID) == LocalNodeID && NormalizeNodeID(project.PrimaryWorkspaceNodeID) == LocalNodeID {
			fmt.Fprintf(&b, "- 主工作目录: `%s`\n", ws)
		}
		if isolated {
			if strings.TrimSpace(opts.WorktreePath) != "" {
				fmt.Fprintf(&b, "- 当前隔离工作目录 (worktree): `%s`\n", strings.TrimSpace(opts.WorktreePath))
			}
			if branch := strings.TrimSpace(opts.GitBranch); branch != "" {
				fmt.Fprintf(&b, "- 当前 Git 分支: `%s`\n", branch)
			}
		}
	} else if isolated {
		if strings.TrimSpace(opts.WorktreePath) != "" {
			fmt.Fprintf(&b, "- 当前隔离工作目录 (worktree): `%s`\n", strings.TrimSpace(opts.WorktreePath))
		}
		if branch := strings.TrimSpace(opts.GitBranch); branch != "" {
			fmt.Fprintf(&b, "- 当前 Git 分支: `%s`\n", branch)
		}
		b.WriteString("- 工作目录铁律: 所有文件读写、单测与 `git commit` 必须在上述隔离 worktree 内使用相对路径完成；严禁使用绝对路径写入主仓库目录（越界修改主目录会被系统拦截打回）。\n")
	} else if NormalizeNodeID(role.NodeID) == LocalNodeID {
		if curDir := firstNonEmpty(opts.WorktreePath, project.WorkspaceRoot); curDir != "" {
			fmt.Fprintf(&b, "- 当前工作目录: `%s`\n", curDir)
		}
	}
	if summary := formatProjectWorkspaceModeSummary(project); summary != "" {
		fmt.Fprintf(&b, "- 工作区模式: %s\n", summary)
	}
	if strings.TrimSpace(project.GitRelayBareDir) != "" {
		b.WriteString("- 跨机同步规则: 已启用 Git 中继；拉取跨机同事分支前先执行 `teamctl git sync`，再访问 `origin/<branch>`；提交代码后务必执行 `teamctl git push` 入中继；非 Git 大产物或截图请走 `teamctl exchange put/get`。\n")
	} else if seedID := strings.TrimSpace(project.SeedObjectID); seedID != "" {
		b.WriteString("- 跨机同步规则: 当前为**非 Git 资料快照模式（未启用 Git 中继，切勿依赖 `teamctl git push/sync`）**。各节点启动时各自物化独立副本，本地修改不会自动同步到其他节点或源目录；跨机交接任何代码、文件或报告**必须**先执行 `teamctl exchange put <path>` 并把 `exchange://obj_...` 写入交接回复，接收方用 `teamctl exchange get <uri> --out .` 拉取。若源目录有外部更新需全队同步，请提示人类重新执行 `/workspace` 刷新快照。\n")
	} else if NormalizeNodeID(role.NodeID) != LocalNodeID || NormalizeNodeID(project.PrimaryWorkspaceNodeID) != LocalNodeID {
		b.WriteString("- 跨机同步规则: 当前为**默认项目隔离目录（未绑定外部 Git/资料源，未启用 Git 中继）**。各节点各自维护独立目录，本地文件不会自动同步到其他节点；跨机交接代码/产物一律使用 `teamctl exchange put/get` 传递 `exchange://obj_...`。如需启用多机 Git 分支协作，Leader 可运行 `teamctl workspace enable-git` 或请人类执行 `/workspace <git仓库路径>`。\n")
	}

	if dyn := strings.TrimSpace(opts.StartupDynamicSections); dyn != "" {
		b.WriteByte('\n')
		b.WriteString(dyn)
		b.WriteByte('\n')
	}

	if len(opts.Roster) > 0 && !opts.IncludeStandingInPrompt && strings.TrimSpace(opts.StartupDynamicSections) == "" {
		fmt.Fprintf(&b, "\n## 同项目活跃成员\n")
		for _, member := range opts.Roster {
			if member.MemberStatus == MemberRemoved {
				continue
			}
			leaderTag := ""
			if member.Role.IsLeader {
				leaderTag = ", Leader"
			}
			busyTag := ""
			if member.ActiveBusy {
				busyTag = ", 执行中"
			}
			nodeTag := ""
			if nid := NormalizeNodeID(member.Role.NodeID); nid != LocalNodeID {
				st := "离线"
				if member.NodeOnline {
					st = "在线"
				}
				nodeTag = fmt.Sprintf(", node=%s:%s", nid, st)
			}
			fmt.Fprintf(&b, "- `%s` (%s%s%s%s): %s\n", member.Role.ID, member.Role.Name, leaderTag, busyTag, nodeTag, compactLine(member.Role.Responsibilities, 60))
		}
	}

	appendPromptTaskSection(&b, task, opts, false)

	if store != nil {
		if memSection, err := buildPromptMemorySection(ctx, store, project.ID, role.ID); err != nil {
			return "", err
		} else if memSection != "" {
			b.WriteString("\n")
			b.WriteString(memSection)
		}

		arts, err := store.ListArtifacts(ctx, project.ID, "")
		if err != nil {
			return "", err
		}
		if len(arts) > 10 {
			arts = arts[:10]
		}
		if len(arts) > 0 {
			fmt.Fprintf(&b, "\n## 最近交付物\n")
			for _, a := range arts {
				fmt.Fprintf(&b, "- `%s` (%s v%d): %s\n", a.Title, a.Kind, a.Version, a.Summary)
			}
		}
	}

	appendPromptTriggerSection(&b, msg)

	if !opts.IncludeStandingInPrompt {
		fmt.Fprintf(&b, "\n## 执行提醒\n")
		fmt.Fprintf(&b, "- 标准输出不会发群；所有群回复/话题回复/同事私信/委派/状态更新必须调用 `teamctl`（支持 `teamctl msg send --to ... <<'EOF'`）。\n")
	}

	return b.String(), nil
}

func appendPromptTaskSection(b *strings.Builder, task *Task, opts RunPromptOptions, resumed bool) {
	if task == nil {
		return
	}
	if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n\n") {
		b.WriteByte('\n')
	}
	fmt.Fprintf(b, "## 当前任务 (Spec v%d)\n", task.SpecVersion)
	fmt.Fprintf(b, "- Task ID: `%s`\n", task.ID)
	fmt.Fprintf(b, "- 标题: %s\n", task.Title)
	fmt.Fprintf(b, "- 状态: `%s`\n", task.Status)
	if branch := firstNonEmpty(task.GitBranch, opts.GitBranch); branch != "" {
		fmt.Fprintf(b, "- 任务分支: `%s`\n", branch)
	}
	if task.ThreadRootMsgID != "" {
		fmt.Fprintf(b, "- 所属话题 ID: `%s`\n", task.ThreadRootMsgID)
	}
	if desc := strings.TrimSpace(task.Description); desc != "" {
		if resumed {
			if runes := []rune(desc); len(runes) > resumedTaskDescMaxRunes {
				desc = string(runes[:280]) + fmt.Sprintf("…（完整要求见 `teamctl task view --task #%d`）", task.TaskNumber)
			}
		}
		fmt.Fprintf(b, "- 详细要求:\n%s\n", desc)
	}
	if len(opts.WorkroomMessages) > 0 {
		fmt.Fprintf(b, "\n### 任务工作间近期动态 (`#group:#%d`)\n", task.TaskNumber)
		for _, m := range opts.WorkroomMessages {
			fmt.Fprintf(b, "%s\n", FormatMessageEnvelope(m))
		}
	}
}

func appendPromptTriggerSection(b *strings.Builder, msg InboxMessage) {
	if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n\n") {
		b.WriteByte('\n')
	}
	fmt.Fprintf(b, "## 触发消息\n")
	if msg.FromActor != "" {
		fmt.Fprintf(b, "- 来源: `%s`\n", msg.FromActor)
	}
	if msg.SourceMsgID != "" {
		fmt.Fprintf(b, "- 原消息 ID: `%s`\n", msg.SourceMsgID)
	}
	if atts := formatInboxAttachments(msg.AttachmentsJSON); len(atts) > 0 {
		fmt.Fprintf(b, "\n### 随附图片/文件\n%s\n", strings.Join(atts, "\n"))
	}
	fmt.Fprintf(b, "\n%s\n", strings.TrimSpace(msg.Content))
}

func buildPromptMemorySection(ctx context.Context, store *Store, projectID, roleID string) (string, error) {
	if store == nil {
		return "", nil
	}
	type memEntry struct {
		label string
		mem   Memory
	}
	deduped := map[string]memEntry{}
	var keys []string
	for _, q := range []struct {
		label string
		scope MemoryScope
		id    string
	}{
		{"global", MemoryScopeGlobal, "global"},
		{"role", MemoryScopeRole, roleID},
		{"project", MemoryScopeProject, projectID},
	} {
		mems, err := store.ListActiveMemories(ctx, q.scope, q.id, "")
		if err != nil {
			return "", err
		}
		for _, m := range mems {
			dk := string(q.scope) + "::" + m.Key
			prev, exists := deduped[dk]
			if !exists {
				deduped[dk] = memEntry{label: q.label, mem: m}
				keys = append(keys, dk)
				continue
			}
			if m.Version > prev.mem.Version || (m.Version == prev.mem.Version && m.UpdatedAt.After(prev.mem.UpdatedAt)) {
				deduped[dk] = memEntry{label: q.label, mem: m}
			}
		}
	}
	if len(keys) == 0 {
		return "", nil
	}
	entries := make([]memEntry, 0, len(keys))
	for _, k := range keys {
		entries = append(entries, deduped[k])
	}
	// Keep newest rules first so capping drops oldest entries rather than recent agreements.
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].mem.UpdatedAt.Equal(entries[j].mem.UpdatedAt) {
			return entries[i].mem.UpdatedAt.After(entries[j].mem.UpdatedAt)
		}
		return entries[i].mem.Key < entries[j].mem.Key
	})

	var lines []string
	totalRunes := 0
	omitted := 0
	for _, e := range entries {
		if len(lines) >= promptMemoryMaxEntries {
			omitted++
			continue
		}
		content := strings.TrimSpace(e.mem.Content)
		if runes := []rune(content); len(runes) > promptMemoryEntryRunes {
			content = string(runes[:promptMemoryEntryRunes-1]) + fmt.Sprintf("…（完整内容见 `teamctl memory get --scope %s --key %q`）", e.label, e.mem.Key)
		}
		line := fmt.Sprintf("- [%s] `%s` (v%d): %s", e.label, e.mem.Key, e.mem.Version, content)
		lineRunes := len([]rune(line))
		if len(lines) > 0 && totalRunes+lineRunes > promptMemoryTotalRunes {
			omitted++
			continue
		}
		lines = append(lines, line)
		totalRunes += lineRunes
	}
	if omitted > 0 {
		lines = append(lines, fmt.Sprintf("- …（其余 %d 条生效记忆已折叠，按需执行 `teamctl memory get` 查询）", omitted))
	}
	return "## 生效记忆与约定\n" + strings.Join(lines, "\n") + "\n", nil
}

// FormatInboxAttachments renders attachment metadata from serialized attachment JSON lines.
func FormatInboxAttachments(rawJSON string) []string {
	return formatInboxAttachments(rawJSON)
}

func formatInboxAttachments(rawJSON string) []string {
	rawJSON = strings.TrimSpace(rawJSON)
	if rawJSON == "" || rawJSON == "[]" || rawJSON == "null" {
		return nil
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &items); err != nil || len(items) == 0 {
		return nil
	}
	var lines []string
	for _, it := range items {
		if len(it) == 0 {
			continue
		}
		typ, _ := it["type"].(string)
		mimeType, _ := it["mimeType"].(string)
		name, _ := it["name"].(string)
		if name == "" {
			name, _ = it["fileName"].(string)
		}
		path, _ := it["path"].(string)
		if path == "" {
			path, _ = it["localPath"].(string)
		}
		if path == "" {
			path, _ = it["url"].(string)
		}
		var parts []string
		if typ != "" {
			parts = append(parts, typ)
		}
		if name != "" {
			parts = append(parts, name)
		}
		if mimeType != "" {
			parts = append(parts, mimeType)
		}
		if path != "" {
			parts = append(parts, "`"+path+"`")
		}
		if len(parts) > 0 {
			lines = append(lines, "- "+strings.Join(parts, " · "))
		}
	}
	return lines
}
