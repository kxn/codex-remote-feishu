package team

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
)

const handbookSyncCooldown = 5 * time.Second

// ProjectAnnouncementClient abstracts Feishu group-announcement reads/writes
// used as the project-level shared handbook ("项目版 AGENTS.md").
type ProjectAnnouncementClient interface {
	GetChatAnnouncement(ctx context.Context, gatewayID, chatID string) (feishu.ProjectChatAnnouncementMeta, error)
	ReadChatAnnouncementText(ctx context.Context, gatewayID, chatID string) (feishu.ProjectChatAnnouncement, error)
	ReplaceChatAnnouncement(ctx context.Context, gatewayID, chatID, markdown string) (int, error)
}

// HandbookPreset defines a starter template for project-specific collaboration rules.
type HandbookPreset struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Template    string `json:"template"`
}

var handbookPresets = []HandbookPreset{
	{
		ID:          "fine",
		Name:        "精管互动模式",
		Description: "关键设计、拆单与重要取舍先和人确认；允许指定成员在群里直接与人类讨论细节。",
		Template: "# 项目手册\n\n" +
			"## 协作与开发原则\n" +
			"- 协作粒度：精管互动模式 — 需求拆解、关键方案选型与页面基准先发决策卡/摘要与人类对齐后再大步实现。\n" +
			"- 直接互动权限：关键执行角色在遇到需求细节歧义或需要确认方案时，可在主群直接 `@` 人类或请 Leader 发决策卡讨论。\n" +
			"- 验收与交付：每个阶段完成提供可验证证据（改了什么、跑了什么测试、结果如何），再进入下一阶段。\n\n" +
			"## 项目公共知识（跨机可读约定）\n" +
			"- 代码/资料来源：Git 仓用 `/workspace <路径或node:路径>` 启用跨机中继（支持 `teamctl git sync/push`）；非 Git 目录仅单向分发 Seed 快照，跨机交接代码/报告走 `teamctl exchange put/get`\n" +
			"- 跨机可达服务器 / 运行环境：（写节点名、内网 IP/域名或端口，避免只写 `localhost`）\n" +
			"- 常用构建与测试命令：（可按 Linux / Windows 分别列出）\n" +
			"- 其他注意事项：（公共文档优先放云文档或 `exchange://`，勿只贴单机绝对路径）",
	},
	{
		ID:          "standard",
		Name:        "标准研发闭环",
		Description: "Leader 发短计划防跑偏，任务工作间内闭环开发与独立验收，关键拍板发决策卡，最终汇总交付。",
		Template: "# 项目手册\n\n" +
			"## 协作与开发原则\n" +
			"- 协作粒度：标准研发闭环 — 预计耗时 >30s 先发 2-3 行防跑偏计划，随后任务在 `#group:#N` 工作间内闭环开发与独立验收。\n" +
			"- 拍板规则：内部可逆技术细节团队自决；涉及方向取舍、破坏性变更或高风险外部操作时发决策卡请人类拍板。\n" +
			"- 验收与交付：全部任务通过独立验收后，由 Leader 在主群最底部发送结构化总结卡片并 `@` 人类。\n\n" +
			"## 项目公共知识（跨机可读约定）\n" +
			"- 代码/资料来源：Git 仓用 `/workspace <路径或node:路径>` 启用跨机中继；非 Git 目录仅单向分发 Seed 快照，跨机交接走 `teamctl exchange put/get`\n" +
			"- 跨机可达服务器 / 运行环境：（写节点名、内网 IP/域名，勿写 `localhost`）\n" +
			"- 常用构建与测试命令：（待补充）\n" +
			"- 其他注意事项：（待补充）",
	},
	{
		ID:          "result",
		Name:        "只看最终结果",
		Description: "非不可逆/高风险事项全部自主推进，减少过程汇报与打扰，只在高风险拍板或最终验收完成后交付结果。",
		Template: "# 项目手册\n\n" +
			"## 协作与开发原则\n" +
			"- 协作粒度：只看最终结果 — 需求明确后团队自主拆单、实现、修 bug 并完成独立验收，不在主群发开局长计划或中间过程汇报。\n" +
			"- 拍板规则：仅当目标严重不清或涉及不可逆/高风险外部变更时发决策卡；其余偏好取舍按合理默认值直接推进。\n" +
			"- 验收与交付：全部验证通过后，由 Leader 直接发最终结果总结卡（含关键结论与验证证据）并 `@` 人类。\n\n" +
			"## 项目公共知识（跨机可读约定）\n" +
			"- 代码/资料来源：Git 仓用 `/workspace <路径或node:路径>` 启用跨机中继；非 Git 目录仅单向分发 Seed 快照，跨机交接走 `teamctl exchange put/get`\n" +
			"- 跨机可达服务器 / 运行环境：（写节点名、内网 IP/域名，勿写 `localhost`）\n" +
			"- 常用构建与测试命令：（待补充）\n" +
			"- 其他注意事项：（待补充）",
	},
}

// ListHandbookPresets returns the ordered starter presets for project handbooks.
func ListHandbookPresets() []HandbookPreset {
	out := make([]HandbookPreset, len(handbookPresets))
	copy(out, handbookPresets)
	return out
}

// LookupHandbookPreset finds a preset by id or common Chinese alias.
func LookupHandbookPreset(id string) (HandbookPreset, bool) {
	norm := strings.ToLower(strings.TrimSpace(id))
	switch norm {
	case "fine", "detailed", "interactive", "精管", "精管互动", "精管互动模式":
		norm = "fine"
	case "standard", "default", "闭环", "标准", "标准研发闭环":
		norm = "standard"
	case "result", "autonomous", "results", "结果", "只看结果", "只看最终结果", "只看最终结果模式":
		norm = "result"
	}
	for _, p := range handbookPresets {
		if p.ID == norm {
			return p, true
		}
	}
	return HandbookPreset{}, false
}

type handbookProjectState struct {
	lastCheckedAt       time.Time
	readDisabled        bool
	writeDisabled       bool
	lastWrittenRevision int
	lastWrittenHash     string
}

type handbookController struct {
	client   ProjectAnnouncementClient
	mu       sync.Mutex
	projects map[string]*handbookProjectState
}

func newHandbookController(client ProjectAnnouncementClient) *handbookController {
	return &handbookController{
		client:   client,
		projects: map[string]*handbookProjectState{},
	}
}

func (h *handbookController) stateLocked(projectID string) *handbookProjectState {
	if h.projects == nil {
		h.projects = map[string]*handbookProjectState{}
	}
	st := h.projects[projectID]
	if st == nil {
		st = &handbookProjectState{}
		h.projects[projectID] = st
	}
	return st
}

type handbookSyncResult struct {
	Changed        bool
	Notified       bool
	DegradedReason string
}

type handbookWriteResult struct {
	Project            Project
	Revision           int
	Hash               string
	SavedLocally       bool
	AnnouncementSynced bool
	Warning            string
}

func (c *Coordinator) HasAnnouncementClient() bool {
	return c != nil && c.handbook != nil && c.handbook.client != nil
}

func handbookContentHash(content string) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:16])
}

func (c *Coordinator) resolveHandbookGateway(ctx context.Context, project Project) string {
	if c == nil || c.store == nil {
		return ""
	}
	if leaderID := strings.TrimSpace(project.LeaderRoleID); leaderID != "" {
		if r, err := c.store.GetRole(ctx, leaderID); err == nil && strings.TrimSpace(r.GatewayID) != "" {
			return strings.TrimSpace(r.GatewayID)
		}
	}
	members, err := c.store.ListProjectMembers(ctx, project.ID)
	if err == nil {
		for _, m := range members {
			if m.Status == MemberRemoved {
				continue
			}
			if r, rErr := c.store.GetRole(ctx, m.RoleID); rErr == nil && strings.TrimSpace(r.GatewayID) != "" {
				return strings.TrimSpace(r.GatewayID)
			}
		}
	}
	return ""
}

// SyncProjectHandbook checks the Feishu group announcement for project-level
// collaboration rules & shared knowledge and refreshes the cached DB copy when changed.
func (c *Coordinator) SyncProjectHandbook(ctx context.Context, projectID string, force bool) (Project, handbookSyncResult, error) {
	if c == nil || c.store == nil {
		return Project{}, handbookSyncResult{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	project, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return Project{}, handbookSyncResult{}, err
	}
	if c.handbook == nil || c.handbook.client == nil || strings.TrimSpace(project.ChatID) == "" {
		return project, handbookSyncResult{}, nil
	}
	now := c.cfg.Now().UTC()
	c.handbook.mu.Lock()
	st := c.handbook.stateLocked(project.ID)
	if !force {
		if st.readDisabled {
			c.handbook.mu.Unlock()
			return project, handbookSyncResult{DegradedReason: "group announcement read disabled"}, nil
		}
		if !st.lastCheckedAt.IsZero() && now.Sub(st.lastCheckedAt) < handbookSyncCooldown {
			c.handbook.mu.Unlock()
			return project, handbookSyncResult{}, nil
		}
	} else {
		st.readDisabled = false
	}
	lastWrittenRev := st.lastWrittenRevision
	lastWrittenHash := st.lastWrittenHash
	c.handbook.mu.Unlock()

	gwID := c.resolveHandbookGateway(ctx, project)
	if gwID == "" {
		return project, handbookSyncResult{}, nil
	}
	meta, err := c.handbook.client.GetChatAnnouncement(ctx, gwID, project.ChatID)
	if err != nil {
		if isAnnouncementPermissionOrOwnerError(err) {
			c.handbook.mu.Lock()
			c.handbook.stateLocked(project.ID).readDisabled = true
			c.handbook.mu.Unlock()
			return project, handbookSyncResult{DegradedReason: err.Error()}, nil
		}
		return project, handbookSyncResult{DegradedReason: err.Error()}, nil
	}
	if !force && meta.RevisionID > 0 && meta.RevisionID == project.HandbookRevision && strings.TrimSpace(project.HandbookContent) != "" {
		c.handbook.mu.Lock()
		c.handbook.stateLocked(project.ID).lastCheckedAt = now
		c.handbook.mu.Unlock()
		return project, handbookSyncResult{}, nil
	}
	ann, err := c.handbook.client.ReadChatAnnouncementText(ctx, gwID, project.ChatID)
	if err != nil {
		if isAnnouncementPermissionOrOwnerError(err) {
			c.handbook.mu.Lock()
			c.handbook.stateLocked(project.ID).readDisabled = true
			c.handbook.mu.Unlock()
		}
		return project, handbookSyncResult{DegradedReason: err.Error()}, nil
	}

	content := strings.TrimSpace(strings.ReplaceAll(ann.Content, "\r\n", "\n"))
	newHash := handbookContentHash(content)
	oldHash := strings.TrimSpace(project.HandbookHash)
	if err := c.store.UpdateProjectHandbook(ctx, project.ID, ann.RevisionID, content, newHash, now); err != nil {
		return project, handbookSyncResult{}, err
	}
	project.HandbookRevision = ann.RevisionID
	project.HandbookContent = content
	project.HandbookHash = newHash
	project.HandbookSyncedAt = now

	c.handbook.mu.Lock()
	st = c.handbook.stateLocked(project.ID)
	st.lastCheckedAt = now
	c.handbook.mu.Unlock()

	res := handbookSyncResult{Changed: newHash != oldHash}
	isOwnWrite := (ann.RevisionID > 0 && ann.RevisionID == lastWrittenRev) || (newHash != "" && newHash == lastWrittenHash)
	if content != "" && newHash != oldHash && !isOwnWrite {
		notice := fmt.Sprintf("📋 已同步最新版群公告「项目手册」(rev %d)，团队后续将按新规范执行。", ann.RevisionID)
		_, _, _ = c.store.AppendMessage(ctx, TeamMessage{
			ProjectID:  project.ID,
			Target:     "#group",
			SenderType: "system",
			SenderID:   "system:handbook",
			SenderName: "系统",
			Kind:       "system",
			Body:       notice,
		})
		c.postGuardFeishuNotice(ctx, project.ID, "", notice, false)
		res.Notified = true
	}
	return project, res, nil
}

// WriteProjectHandbook updates the project's Feishu group announcement (or saves
// locally if announcement write permissions are unavailable) and caches it in team.db.
func (c *Coordinator) WriteProjectHandbook(ctx context.Context, projectID, content string) (handbookWriteResult, error) {
	if c == nil || c.store == nil {
		return handbookWriteResult{}, fmt.Errorf("coordinator store unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	project, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return handbookWriteResult{}, err
	}
	content = strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if content == "" {
		return handbookWriteResult{}, fmt.Errorf("handbook content cannot be empty")
	}
	hash := handbookContentHash(content)
	now := c.cfg.Now().UTC()
	out := handbookWriteResult{Project: project, Revision: project.HandbookRevision, Hash: hash, SavedLocally: true}

	if c.handbook != nil && c.handbook.client != nil && strings.TrimSpace(project.ChatID) != "" {
		gwID := c.resolveHandbookGateway(ctx, project)
		if gwID != "" {
			c.handbook.mu.Lock()
			st := c.handbook.stateLocked(project.ID)
			st.lastWrittenHash = hash
			c.handbook.mu.Unlock()

			rev, wErr := c.handbook.client.ReplaceChatAnnouncement(ctx, gwID, project.ChatID, content)
			if wErr != nil {
				if isAnnouncementPermissionOrOwnerError(wErr) {
					c.handbook.mu.Lock()
					c.handbook.stateLocked(project.ID).writeDisabled = true
					c.handbook.mu.Unlock()
				}
				out.Warning = fmt.Sprintf("已保存到团队本地项目手册，但写回飞书群公告失败（%v）；如需人机直接在群公告协作，请开通 `im:chat.announcement:write_only` 并允许成员/机器人编辑群信息。", wErr)
			} else {
				out.AnnouncementSynced = true
				out.Revision = rev
				c.handbook.mu.Lock()
				st := c.handbook.stateLocked(project.ID)
				st.lastWrittenRevision = rev
				st.lastWrittenHash = hash
				st.lastCheckedAt = now
				st.readDisabled = false
				st.writeDisabled = false
				c.handbook.mu.Unlock()
			}
		}
	}

	if err := c.store.UpdateProjectHandbook(ctx, project.ID, out.Revision, content, hash, now); err != nil {
		return handbookWriteResult{}, err
	}
	out.Project.HandbookRevision = out.Revision
	out.Project.HandbookContent = content
	out.Project.HandbookHash = hash
	out.Project.HandbookSyncedAt = now
	return out, nil
}

func isAnnouncementPermissionOrOwnerError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := feishu.ExtractPermissionGap(err); ok {
		return true
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		if apiErr.Code == 99991672 || apiErr.Code == 232014 || apiErr.Code == 232033 {
			return true
		}
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "99991672") ||
		strings.Contains(lower, "232014") ||
		strings.Contains(lower, "232033") ||
		strings.Contains(lower, "only the group owner") ||
		strings.Contains(lower, "only chat owner")
}

func (g *GroupIngress) initProjectHandbookOnboarding(ctx context.Context, project Project, leader Role, replyGW string) {
	if g == nil || g.coord == nil || !g.coord.HasAnnouncementClient() {
		return
	}
	synced, _, _ := g.coord.SyncProjectHandbook(ctx, project.ID, true)
	if strings.TrimSpace(synced.HandbookContent) != "" {
		g.enqueueTextNotice(ctx, replyGW, project.ChatID, "",
			fmt.Sprintf("📋 已加载群公告作为本项目共享手册（rev %d），全队将按该规范执行。", synced.HandbookRevision))
		return
	}
	if strings.TrimSpace(leader.ID) == "" {
		return
	}
	prompt := fmt.Sprintf(
		"当前飞书群（项目 `%s`）刚刚初始化，群公告「项目手册」尚为空。\n"+
			"请用中文向人类打个招呼，并调用 `teamctl decision ask` 发起一次简短的开局协作确认，询问人类希望本项目采用哪种协作方式：\n"+
			"- 选项1：`精管互动模式`（关键方案与阶段产出先与人对齐，指定成员可直接互动）\n"+
			"- 选项2：`标准研发闭环`（Leader 先发短计划，工作间内开发+独立验收，关键决策发卡，终局汇总）\n"+
			"- 选项3：`只看最终结果`（减少过程打扰，自主完成实现与验收后直接交付最终结果）\n"+
			"同时提示人类：也可以直接在卡片「补充意见」框或群里自由描述开发原则及跨机公共知识（如代码是 Git 中继还是非 Git `exchange://` 交接、可用服务器内网地址、构建测试命令等），我们边聊边定制。\n"+
			"人类回复后，你通过 `teamctl handbook set` 将商定的原则与公共知识写入群公告。",
		project.Name,
	)
	if _, inserted, err := g.store.EnqueueInbox(ctx, InboxMessage{
		DedupKey:     "handbook-onboarding:" + project.ID,
		ProjectID:    project.ID,
		TargetRoleID: leader.ID,
		FromActor:    "system:handbook-onboarding",
		Content:      prompt,
	}); err == nil && inserted {
		g.coord.Wake()
	}
}
