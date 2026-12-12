package team

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ConsoleLinkResult describes a generated read-only console URL for a team project.
type ConsoleLinkResult struct {
	URL         string
	LocalOnly   bool
	ExpiresAt   time.Time
	NetworkMode string
}

// ConsoleLinkIssuer issues temporary external or local console links for a team project.
type ConsoleLinkIssuer interface {
	NeedsAsyncPrepare() bool
	IssueConsoleLink(ctx context.Context, projectID string) (ConsoleLinkResult, error)
}

// SetConsoleLinkIssuer registers the console link issuer used by the `/console` command.
func (g *GroupIngress) SetConsoleLinkIssuer(issuer ConsoleLinkIssuer) {
	if g == nil {
		return
	}
	g.consoleIssuer = issuer
}

func (g *GroupIngress) handleConsoleCommand(ctx context.Context, replyGW, chatID, replyToMsgID string, project Project) {
	if g == nil || g.coord == nil || g.store == nil {
		return
	}
	if g.consoleIssuer == nil {
		g.enqueueTextNotice(ctx, replyGW, chatID, replyToMsgID, "当前运行环境尚未启用 Web 控制台外链服务。")
		return
	}

	if !g.consoleIssuer.NeedsAsyncPrepare() {
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		res, err := g.consoleIssuer.IssueConsoleLink(reqCtx, project.ID)
		cancel()
		if err != nil {
			g.enqueueTextNotice(ctx, replyGW, chatID, replyToMsgID, fmt.Sprintf("生成控制台链接失败：%v", err))
			return
		}
		g.enqueueConsoleCard(ctx, replyGW, chatID, replyToMsgID, project, res)
		return
	}

	g.enqueueTextNotice(ctx, replyGW, chatID, replyToMsgID, "正在准备 AI 团队只读控制台外链，首次启动外部通道可能需要几十秒，请稍候。")
	issuer := g.consoleIssuer
	go func() {
		reqCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		res, err := issuer.IssueConsoleLink(reqCtx, project.ID)
		if err != nil {
			g.enqueueTextNotice(context.Background(), replyGW, chatID, replyToMsgID, fmt.Sprintf("生成控制台链接失败：%v", err))
			return
		}
		g.enqueueConsoleCard(context.Background(), replyGW, chatID, replyToMsgID, project, res)
	}()
}

func (g *GroupIngress) enqueueConsoleCard(ctx context.Context, replyGW, chatID, replyToMsgID string, project Project, res ConsoleLinkResult) {
	if g == nil || g.store == nil {
		return
	}
	title := fmt.Sprintf("AI 团队只读控制台 · %s", firstNonEmptyTrimmed(project.Name, project.ID))
	subtitle := "仅用于实时观测进度、讨论与产物；审批、停启与指令请在飞书群操作"
	var body strings.Builder
	fmt.Fprintf(&body, "**[点击打开只读控制台](%s)**\n\n", res.URL)
	fmt.Fprintf(&body, "访问地址：`%s`\n", res.URL)
	if res.LocalOnly {
		body.WriteString("访问范围：仅限本机浏览器访问（当前网络模式为 local）\n")
	} else if !res.ExpiresAt.IsZero() {
		fmt.Fprintf(&body, "入场链接有效期至：`%s`\n", res.ExpiresAt.Local().Format("2006-01-02 15:04:05"))
	}
	body.WriteString("\n- 页面保持打开会自动续期访问会话（空闲 2 小时过期，最长 7 天）\n")
	body.WriteString("- 支持在手机浏览器“添加到主屏幕”以应用视图查看")

	if _, err := g.store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID:    replyGW,
		ChatID:       chatID,
		ReplyToMsgID: replyToMsgID,
		MsgKind:      OutboxKindCard,
		PayloadJSON: marshalOutboxCardPayload(outboxCardPayload{
			Title:    title,
			Subtitle: subtitle,
			Body:     body.String(),
		}),
	}); err == nil && g.coord != nil && g.coord.outbox != nil {
		g.coord.outbox.Wake()
	}
}
