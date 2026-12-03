package team

import (
	"context"
	"fmt"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func (g *GroupIngress) handleWorkspaceCommand(
	ctx context.Context,
	replyGW string,
	chatID string,
	project Project,
	action control.Action,
	arg string,
) {
	targetSpec := strings.TrimSpace(arg)
	if targetSpec == "" {
		cur := FormatNodeWorkspaceSpec(project.PrimaryWorkspaceNodeID, project.WorkspaceRoot)
		if cur == "" {
			cur = "(未绑定，使用团队默认隔离目录)"
		}
		var extras []string
		if strings.TrimSpace(project.GitRelayBareDir) != "" {
			extras = append(extras, "跨机 Git 中继：已启用 (`refs/team/*`)")
		} else if strings.TrimSpace(project.SeedObjectID) != "" {
			extras = append(extras, fmt.Sprintf("非 Git Seed 快照：`exchange://%s`", strings.TrimSpace(project.SeedObjectID)))
		}
		msg := fmt.Sprintf("当前工作区：%s\n用法：`/workspace <绝对目录路径>` 或 `/workspace <node_id>:<绝对目录路径>`", cur)
		if len(extras) > 0 {
			msg += "\n" + strings.Join(extras, "\n")
		}
		g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, msg)
		return
	}
	_, notice, err := g.coord.BindProjectWorkspace(ctx, project.ID, targetSpec)
	if err != nil {
		g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, fmt.Sprintf("绑定工作区失败：%v", err))
		return
	}
	g.coord.ClearWorkspaceUnavailableNotice(project.ID)
	g.enqueueTextNotice(ctx, replyGW, chatID, action.MessageID, notice)
}
