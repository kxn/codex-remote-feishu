package team

import (
	"context"
	"fmt"
	"strings"
)

func BuildRunPrompt(ctx context.Context, store *Store, project Project, role Role, task *Task, msg InboxMessage) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var b strings.Builder

	fmt.Fprintf(&b, "# AI 团队协作执行简报\n\n")
	fmt.Fprintf(&b, "## 你的身份\n")
	fmt.Fprintf(&b, "- Role ID: `%s`\n", role.ID)
	fmt.Fprintf(&b, "- 名称: %s (Leader: %t)\n", role.Name, role.IsLeader)
	if resp := strings.TrimSpace(role.Responsibilities); resp != "" {
		fmt.Fprintf(&b, "- 职责: %s\n", resp)
	}

	fmt.Fprintf(&b, "\n## 当前项目\n")
	fmt.Fprintf(&b, "- Project ID: `%s`\n", project.ID)
	fmt.Fprintf(&b, "- 项目名称: %s\n", project.Name)
	fmt.Fprintf(&b, "- 参与模式: %s\n", project.ParticipationMode)
	if strings.TrimSpace(project.WorkspaceRoot) != "" {
		fmt.Fprintf(&b, "- 主工作目录: `%s`\n", project.WorkspaceRoot)
	}

	if task != nil {
		fmt.Fprintf(&b, "\n## 当前任务 (Spec v%d)\n", task.SpecVersion)
		fmt.Fprintf(&b, "- Task ID: `%s`\n", task.ID)
		fmt.Fprintf(&b, "- 标题: %s\n", task.Title)
		fmt.Fprintf(&b, "- 状态: `%s`\n", task.Status)
		if task.ThreadRootMsgID != "" {
			fmt.Fprintf(&b, "- 所属话题 ID: `%s`\n", task.ThreadRootMsgID)
		}
		if desc := strings.TrimSpace(task.Description); desc != "" {
			fmt.Fprintf(&b, "- 详细要求:\n%s\n", desc)
		}
	}

	if store != nil {
		var memLines []string
		for _, q := range []struct {
			label string
			scope MemoryScope
			id    string
		}{
			{"global", MemoryScopeGlobal, "global"},
			{"role", MemoryScopeRole, role.ID},
			{"project", MemoryScopeProject, project.ID},
		} {
			mems, err := store.ListActiveMemories(ctx, q.scope, q.id, "")
			if err != nil {
				return "", err
			}
			for _, m := range mems {
				memLines = append(memLines, fmt.Sprintf("- [%s] `%s` (v%d): %s", q.label, m.Key, m.Version, m.Content))
			}
		}
		if len(memLines) > 0 {
			fmt.Fprintf(&b, "\n## 生效记忆与约定\n%s\n", strings.Join(memLines, "\n"))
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

	fmt.Fprintf(&b, "\n## 触发消息\n")
	if msg.FromActor != "" {
		fmt.Fprintf(&b, "- 来源: `%s`\n", msg.FromActor)
	}
	if msg.SourceMsgID != "" {
		fmt.Fprintf(&b, "- 原消息 ID: `%s`\n", msg.SourceMsgID)
	}
	fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(msg.Content))

	fmt.Fprintf(&b, "\n## 显式协作工具契约 (`teamctl`)\n")
	fmt.Fprintf(&b, "- 注意：你在标准输出打印的普通文本**不会**自动发送到飞书群。所有对人类或同事的正式交付、汇报、委派、提问与记忆沉淀，必须通过 `teamctl`（使用注入的 `TEAMCTL_URL` 与 `TEAMCTL_TOKEN` 环境变量）显式调用。\n")
	fmt.Fprintf(&b, "- 发群消息/话题讨论/给同事发消息: `teamctl msg send --to group|thread|role:<role_id> [--thread <id>] --text \"...\"`\n")
	fmt.Fprintf(&b, "- 拆解委派任务: `teamctl delegate --to <role_id> --title \"...\" --desc \"...\" [--parent <task_id>]`\n")
	fmt.Fprintf(&b, "- 更新任务状态: `teamctl task update --id <task_id> --status running|review|done|failed|canceled --summary \"...\"`\n")
	fmt.Fprintf(&b, "- 发布交付物: `teamctl artifact publish --kind report|doc|file|patch --title \"...\" --summary \"...\" [--path ... --url-ref ... --doc-token ... --task ... --notify]`\n")
	fmt.Fprintf(&b, "- 请求人类拍板: `teamctl decision ask --task <task_id> --question \"...\" --option \"A\" --option \"B\"`\n")
	fmt.Fprintf(&b, "- 读写/撤销长期记忆: `teamctl memory put|get|revoke --scope project|role|global ...`\n")

	return b.String(), nil
}
