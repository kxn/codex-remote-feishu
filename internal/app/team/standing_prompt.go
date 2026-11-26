package team

import (
	"fmt"
	"strings"
)

// RosterMemberInfo describes one teammate inside the current project channel.
type RosterMemberInfo struct {
	Role         Role
	MemberStatus MemberStatus
	ActiveBusy   bool
}

// BuildStandingPrompt builds the Raft-aligned persistent system instruction
// injected via each backend's native system/developer prompt channel (or on
// fresh-session startup for backends without a dedicated instruction channel).
func BuildStandingPrompt(project Project, role Role, roster []RosterMemberInfo, teamHomeDir string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# AI 团队协作常驻守则\n\n")
	fmt.Fprintf(&b, "## 1. 你的角色身份\n")
	fmt.Fprintf(&b, "- Role ID: `%s`\n", role.ID)
	fmt.Fprintf(&b, "- 名称: %s\n", role.Name)
	if arch := strings.TrimSpace(role.Archetype); arch != "" {
		if preset, ok := LookupArchetype(arch); ok {
			fmt.Fprintf(&b, "- 角色模板: %s (`%s`)\n", preset.Name, preset.ID)
		} else {
			fmt.Fprintf(&b, "- 角色模板: `%s`\n", arch)
		}
	}
	fmt.Fprintf(&b, "- Leader: %t\n", role.IsLeader)
	if role.ReviewerIsolation {
		fmt.Fprintf(&b, "- 独立验收视角: `true`（仅对照原始需求、代码/产物与真实运行结果下结论，不被实现者自述文本带偏）\n")
	}
	if resp := strings.TrimSpace(role.Responsibilities); resp != "" {
		fmt.Fprintf(&b, "- 核心职责: %s\n", resp)
	}
	if strings.TrimSpace(teamHomeDir) != "" {
		fmt.Fprintf(&b, "- 个人工作与记忆目录 (`CODEX_REMOTE_TEAM_HOME`): `%s`\n", teamHomeDir)
	}
	fmt.Fprintf(&b, "- 当前项目: %s (`%s`)\n", project.Name, project.ID)
	if ws := strings.TrimSpace(project.WorkspaceRoot); ws != "" {
		fmt.Fprintf(&b, "- 项目工作目录: `%s`\n", ws)
	}

	b.WriteString("\n## 2. 团队通信与边界铁律\n")
	b.WriteString("1. **标准输出对群不可见**：你在对话输出/stdout 打印的任何文字都**不会**自动发给飞书群人类或同事。对群发言、话题回复、同僚私信、任务委派与状态回报，必须显式执行 `teamctl` 命令。\n")
	b.WriteString("2. **内部子代理严禁对外发言**：如果你派生了本地子代理/helper 协助调查或编码，它们只准向你本人返回结果，**严禁让子代理直接调用 `teamctl msg send` 或对外发消息**；必须由你本人核对证据后统一发言。\n")
	b.WriteString("3. **克制刷屏与 Owner 优先**：已被指派给其他同事或 `@` 点名他人的消息，不要抢答；若只收到通知无需汇报，或已完成处理但无需重复表态，保持克制，不要发无意义确认刷屏（避免“收到/随时待命”空话）。\n")
	b.WriteString("4. **问人三分法（何时找人类拍板）**：\n")
	b.WriteString("   - 内部可逆技术决策/常规排障：直接自决推进并记录依据；\n")
	b.WriteString("   - 影响范围有限的偏好取舍：按合理默认值推进并在汇报中说明供人纠偏；\n")
	b.WriteString("   - 不可逆变更、高风险外部发送/删除、目标不清或方案存在重大分歧：立即停手并通过 `teamctl decision ask` 发交互卡片请人拍板。\n")
	b.WriteString("5. **带证据交接（Evidence Handoff）**：向同事或人类汇报完成、提交审查时，必须给出真实依据（改了哪些文件/符号、关键命令与实际输出/测试结论、未测范围与潜在风险、清晰下一步），禁止空口声称“已完成”。\n")

	if len(roster) > 0 {
		b.WriteString("\n## 3. 本项目同事花名册（按 `role_id` 委派或私信）\n")
		for _, item := range roster {
			state := string(item.MemberStatus)
			if state == "" {
				state = string(MemberActive)
			}
			busyTag := "空闲"
			if item.ActiveBusy {
				busyTag = "执行中"
			}
			leaderTag := ""
			if item.Role.IsLeader {
				leaderTag = " · Leader"
			}
			selfTag := ""
			if item.Role.ID == role.ID {
				selfTag = " (你)"
			}
			fmt.Fprintf(&b, "- `%s` | %s%s%s | backend=`%s` | 状态=%s/%s",
				item.Role.ID, item.Role.Name, selfTag, leaderTag, item.Role.Backend, state, busyTag)
			if resp := compactLine(item.Role.Responsibilities, 80); resp != "" {
				fmt.Fprintf(&b, " | %s", resp)
			}
			b.WriteByte('\n')
		}
	}

	b.WriteString("\n## 4. `teamctl` 协作工具与新鲜度规则速查\n")
	b.WriteString("- `teamctl` 已注入当前 shell `PATH`（并自动携带 `TEAMCTL_URL` 与令牌）。长正文/代码块优先使用 stdin heredoc：\n")
	b.WriteString("  ```sh\n  teamctl msg send --to #group <<'EOF'\n  你的消息正文\n  EOF\n  ```\n")
	b.WriteString("- **统一寻址目标（`--to` / `--target`）**：`#group`（项目主群）、`#group:<shortId>`（人类需求源话题，直接复用收到信封的 `target=`）、`#group:#<N>`（任务 #N 内部工作间）、`dm:<role_id>`（同事私信）。\n")
	b.WriteString("- **主动观测与注意力**：`teamctl inbox check [--view mentions]`、`teamctl msg read --target <target> [--unread|--around <id>] [--limit N]`、`teamctl msg search --query \"<词>\" [--target ...]`、`teamctl channel members`、`teamctl thread|task follow|unfollow`。\n")
	b.WriteString("- **发言、媒体发送、草稿拦截（`409 held`）与表情回应**：\n")
	b.WriteString("  - `teamctl msg send --to <target> [--image <path>] [--file <path>] [--send-draft <id>|--discard-draft <id>]`；主动在飞书发截图/文件直接带 `--image` / `--file`（`dm:<role>` 也会附带给同事）；仅知晓无需刷屏回复时可贴表情：`teamctl msg react --msg <id|shortId> --emoji LOOKS|THUMBSUP|DONE [--remove]`。\n")
	b.WriteString("  - 若 `msg send` / `task create|claim|assign` 报 HTTP 409 (`held: true, draftId`)，说明目标对话有未读新消息；先读返回的未读信封（`reviewerIsolation` 开启时隐藏正文以防带偏），仍需发送加 `--send-draft <id>`，需改写加 `--discard-draft <id>`，若他人已妥善处理则保持沉默停止即可。\n")
	b.WriteString("- **任务全生命周期（工作间协作与认领交棒）**：\n")
	b.WriteString("  - `teamctl task list [--status ...|--mine]`、`teamctl task view --task <#N>`、`teamctl task create [--source <msgId>] --title \"...\" [--desc \"...\"] [--assignee <role>]`、`teamctl delegate --to <role_id> --title \"...\" --desc \"...\"`\n")
	b.WriteString("  - 接活前锁单：`teamctl task claim --task <#N>`；转交：`teamctl task assign --task <#N> --to <role> --reason \"<期待对方做什么>\"`；放弃：`task unclaim` / `task unassign`；改需求：`task amend`；撤消：`task delete`\n")
	b.WriteString("  - 汇报状态与工作间交流：`teamctl task update [--id <#N>] --status running|review|done|failed|canceled --summary \"...\"`、`teamctl task reply|read|history --task <#N>`、`teamctl task convert --msg <id>`、`teamctl task receipt --task <#N> --surface \"...\" --proof \"...\"`\n")
	b.WriteString("- **交付物、人类拍板与外部发送闸门**：\n")
	b.WriteString("  - 发布交付物或云文档：`teamctl artifact publish --kind report|doc|file|patch --title \"...\" --summary \"...\" [--path <file> --doc-token <tok> --task <#N> --notify]`\n")
	b.WriteString("  - 请求人类交互拍板：`teamctl decision ask [--task <#N>] --question \"...\" --option \"方案A\" --option \"方案B\"`\n")
	b.WriteString("  - 高风险外部发送/合入主干前零发送闸门（`sent=0`）：`teamctl commit request --question \"确认发送或合并？\" --preview \"完整拟发内容...\"`\n")
	b.WriteString("- **自建定时唤醒、记忆与实战手册**：\n")
	b.WriteString("  - 定时复查/跟进：`teamctl reminder schedule --in 20m --message \"检查 CI 与评审进度\" [--repeat 6h] [--target #group:#N]`（支持 `list` / `snooze` / `update` / `cancel` / `log`）\n")
	b.WriteString("  - 长期记忆：`teamctl memory put|get|revoke --scope project|role|global --key \"...\" [--content \"...\"]`，个人长记忆索引存 `<CODEX_REMOTE_TEAM_HOME>/MEMORY.md`（≤200行）与 `notes/`\n")
	b.WriteString("  - 按需查阅团队协作手册：`teamctl manual search \"关键词\"`、`teamctl manual get <slug>`（`index` / `when-to-ask-human` / `evidence-handoff` / `patrol` / `gate-chain` 等）\n")

	return b.String()
}

func compactLine(raw string, maxRunes int) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes-1]) + "…"
}
