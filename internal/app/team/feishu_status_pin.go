package team

import (
	"context"
	"fmt"
	"strings"
)

func (c *Coordinator) notifyTopNoticePermissionDegraded(ctx context.Context, projectID string) {
	if c == nil || c.store == nil {
		return
	}
	notice := "📌 无法自动将「团队实时状态卡」置顶到群顶部（缺少 `im:chat.top_notice:write_only` 权限，或群设置了「仅群主/管理员可置顶」）。状态卡仍会在群内原地刷新；开启权限或将机器人设为群管理员后，发送 `/pin-status` 或点击状态卡 `[刷新]` 即可重新置顶。"
	_, _, _ = c.store.AppendMessage(ctx, TeamMessage{
		ProjectID:  projectID,
		Target:     "#group",
		SenderType: "system",
		SenderID:   "system:status-pin",
		SenderName: "系统",
		Kind:       "system",
		Body:       notice,
	})
	c.postGuardFeishuNotice(ctx, projectID, "", notice, false)
}

// RetryPinStatusCard clears a prior top_notice permission latch and attempts to
// pin the project's latest status card (or flush a fresh card if missing).
func (c *Coordinator) RetryPinStatusCard(ctx context.Context, projectID string, onlyIfDisabled bool) error {
	if c == nil || c.store == nil || c.statusCard == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil
	}
	s := c.statusCard
	s.mu.Lock()
	st := s.ensureProjectStateLocked(projectID)
	wasDisabled := st.topNoticeDisabled
	if onlyIfDisabled && !wasDisabled {
		s.mu.Unlock()
		return nil
	}
	st.topNoticeDisabled = false
	s.mu.Unlock()

	if s.surfaceClient == nil {
		return nil
	}
	snap, ok, err := c.loadProjectStatusSnapshot(ctx, projectID, s.now())
	if err != nil || !ok {
		return err
	}
	msgID := strings.TrimSpace(snap.Project.StatusCardMsgID)
	if msgID == "" {
		return c.FlushStatusCardNow(ctx, projectID)
	}
	if err := s.surfaceClient.PutTopNotice(ctx, snap.GatewayID, snap.Project.ChatID, msgID); err != nil {
		if isTopNoticePermissionOrOwnerError(err) {
			s.mu.Lock()
			s.ensureProjectStateLocked(projectID).topNoticeDisabled = true
			s.mu.Unlock()
		}
		return err
	}
	return nil
}

func (g *GroupIngress) handlePinStatusCommand(ctx context.Context, replyGW, chatID, replyToMsgID string, project Project) {
	if g == nil || g.coord == nil {
		return
	}
	if err := g.coord.RetryPinStatusCard(ctx, project.ID, false); err != nil {
		g.enqueueTextNotice(ctx, replyGW, chatID, replyToMsgID,
			fmt.Sprintf("📌 置顶状态卡失败：%v\n请确认已开通 `im:chat.top_notice:write_only` 权限，或在飞书群设置中允许成员/机器人置顶（或将机器人设为群管理员）。", err))
		return
	}
	g.enqueueTextNotice(ctx, replyGW, chatID, replyToMsgID, "📌 已将「团队实时状态卡」置顶到群顶部。")
}
