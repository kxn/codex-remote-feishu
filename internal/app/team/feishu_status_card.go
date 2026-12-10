package team

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/cardkit"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
)

const (
	defaultStatusTransitionDelay = 1 * time.Second
	defaultStatusPhaseInterval   = 8 * time.Second
	defaultStatusRolloverAge     = 13 * 24 * time.Hour
	statusCardApplyTimeout       = 8 * time.Second
)

// ProjectChatSurfaceClient abstracts group-level Feishu UI operations (pinned
// top notice and doc chat tabs) routed through ProjectChatAPI + CallBroker.
type ProjectChatSurfaceClient interface {
	PutTopNotice(ctx context.Context, gatewayID, chatID, messageID string) error
	CreateDocChatTab(ctx context.Context, gatewayID, chatID, tabName, docURL string) (feishu.ProjectChatTab, error)
	UpdateDocChatTab(ctx context.Context, gatewayID, chatID, tabID, tabName, docURL string) (feishu.ProjectChatTab, error)
}

// StatusCardConfig controls debouncing and rollover cadence for the single
// pinned project live status card per group chat.
type StatusCardConfig struct {
	TransitionDelay  time.Duration
	PhaseMinInterval time.Duration
	RolloverAge      time.Duration
}

// ActiveRunSnapshot represents the coarse runtime phase of an active carrier run.
type ActiveRunSnapshot struct {
	RunID         string
	RoleID        string
	TaskID        string
	Phase         string
	RecentActions []string
	Compacting    bool
	SteerPending  bool
	StallWarning  bool
	SilentFor     time.Duration
	StartedAt     time.Time
}

// ProjectStatusSnapshot bundles all read-model state needed to render the
// mobile-first group status card.
type ProjectStatusSnapshot struct {
	Project     Project
	Roles       map[string]Role
	Members     []ProjectMember
	Tasks       []Task
	Decisions   []HumanDecision
	ActiveRuns  []ActiveRunSnapshot
	GatewayID   string
	GeneratedAt time.Time
}

type projectStatusCardState struct {
	timer             *time.Timer
	flushing          bool
	dirty             bool
	pendingImmediate  bool
	renderGen         uint64
	lastFlushedAt     time.Time
	lastHash          string
	topNoticeDisabled bool
	docTabDisabled    bool
}

type statusCardController struct {
	coord         *Coordinator
	cardClient    FeishuOutboxClient
	surfaceClient ProjectChatSurfaceClient
	cfg           StatusCardConfig

	mu       sync.Mutex
	closed   bool
	projects map[string]*projectStatusCardState
}

func normalizeStatusCardConfig(cfg StatusCardConfig) StatusCardConfig {
	if cfg.TransitionDelay <= 0 {
		cfg.TransitionDelay = defaultStatusTransitionDelay
	}
	if cfg.PhaseMinInterval <= 0 {
		cfg.PhaseMinInterval = defaultStatusPhaseInterval
	}
	if cfg.RolloverAge <= 0 {
		cfg.RolloverAge = defaultStatusRolloverAge
	}
	return cfg
}

func newStatusCardController(coord *Coordinator, cardClient FeishuOutboxClient, surfaceClient ProjectChatSurfaceClient, cfg StatusCardConfig) *statusCardController {
	return &statusCardController{
		coord:         coord,
		cardClient:    cardClient,
		surfaceClient: surfaceClient,
		cfg:           normalizeStatusCardConfig(cfg),
		projects:      map[string]*projectStatusCardState{},
	}
}

func (s *statusCardController) ensureProjectStateLocked(projectID string) *projectStatusCardState {
	if s.projects == nil {
		s.projects = map[string]*projectStatusCardState{}
	}
	st := s.projects[projectID]
	if st == nil {
		st = &projectStatusCardState{}
		s.projects[projectID] = st
	}
	return st
}

func (s *statusCardController) Notify(projectID string, immediate bool) {
	projectID = strings.TrimSpace(projectID)
	if s == nil || s.cardClient == nil || projectID == "" {
		return
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	st := s.ensureProjectStateLocked(projectID)
	if st.flushing {
		st.dirty = true
		if immediate {
			st.pendingImmediate = true
		}
		return
	}
	delay := s.nextDelayLocked(st, now, immediate)
	if st.timer != nil {
		if !immediate || st.pendingImmediate {
			return
		}
		if !st.timer.Stop() {
			st.dirty = true
			st.pendingImmediate = true
			return
		}
	}
	st.pendingImmediate = immediate
	st.timer = time.AfterFunc(delay, func() {
		s.runScheduledFlush(projectID)
	})
}

func (s *statusCardController) nextDelayLocked(st *projectStatusCardState, now time.Time, immediate bool) time.Duration {
	if immediate || st.lastFlushedAt.IsZero() {
		return s.cfg.TransitionDelay
	}
	elapsed := now.Sub(st.lastFlushedAt)
	if elapsed >= s.cfg.PhaseMinInterval {
		return s.cfg.TransitionDelay
	}
	rem := s.cfg.PhaseMinInterval - elapsed
	if rem < s.cfg.TransitionDelay {
		return s.cfg.TransitionDelay
	}
	return rem
}

func (s *statusCardController) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, st := range s.projects {
		if st != nil && st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
	}
}

func (s *statusCardController) RecordRenderedHash(projectID, hash string) {
	projectID = strings.TrimSpace(projectID)
	if s == nil || projectID == "" || hash == "" {
		return
	}
	now := s.now()
	s.mu.Lock()
	st := s.ensureProjectStateLocked(projectID)
	st.renderGen++
	st.lastHash = hash
	st.lastFlushedAt = now
	s.mu.Unlock()
}

func (s *statusCardController) isCurrentRenderGen(projectID string, gen uint64) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.projects[strings.TrimSpace(projectID)]
	return st != nil && st.renderGen == gen
}

func (s *statusCardController) runScheduledFlush(projectID string) {
	ctx, cancel := context.WithTimeout(context.Background(), statusCardApplyTimeout)
	defer cancel()
	_ = s.FlushProjectNow(ctx, projectID)
}

func (s *statusCardController) FlushProjectNow(ctx context.Context, projectID string) error {
	projectID = strings.TrimSpace(projectID)
	if s == nil || s.cardClient == nil || s.coord == nil || s.coord.store == nil || projectID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	st := s.ensureProjectStateLocked(projectID)
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
	st.pendingImmediate = false
	if st.flushing {
		st.dirty = true
		s.mu.Unlock()
		return nil
	}
	st.flushing = true
	st.renderGen++
	renderGen := st.renderGen
	topNoticeDisabled := st.topNoticeDisabled
	lastHash := st.lastHash
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		st.flushing = false
		reschedule := st.dirty && !s.closed
		imm := st.pendingImmediate
		st.dirty = false
		st.pendingImmediate = false
		now := s.now()
		if reschedule && st.timer == nil {
			delay := s.nextDelayLocked(st, now, imm)
			st.pendingImmediate = imm
			st.timer = time.AfterFunc(delay, func() {
				s.runScheduledFlush(projectID)
			})
		}
		s.mu.Unlock()
	}()

	snap, ok, err := s.coord.loadProjectStatusSnapshot(ctx, projectID, s.now())
	if err != nil || !ok {
		return err
	}

	now := snap.GeneratedAt
	needsRollover := strings.TrimSpace(snap.Project.StatusCardMsgID) == "" ||
		(!snap.Project.StatusCardCreatedAt.IsZero() && now.Sub(snap.Project.StatusCardCreatedAt.UTC()) >= s.cfg.RolloverAge)

	_, contentHash := BuildProjectStatusCardOperation(snap, false)
	if !needsRollover && contentHash == lastHash {
		return nil
	}

	if !needsRollover {
		patchOp, _ := BuildProjectStatusCardOperation(snap, true)
		err := s.cardClient.Apply(ctx, []feishu.Operation{patchOp})
		if err == nil {
			if s.isCurrentRenderGen(projectID, renderGen) {
				now := s.now()
				s.mu.Lock()
				if cur := s.projects[projectID]; cur != nil && cur.renderGen == renderGen {
					cur.lastHash = contentHash
					cur.lastFlushedAt = now
				}
				s.mu.Unlock()
			}
			return nil
		}
		if !isCardPatchExpiredOrMissing(err) {
			log.Printf("team status card patch skipped (%s): %v", projectID, err)
			return err
		}
		needsRollover = true
	}

	sendOp, _ := BuildProjectStatusCardOperation(snap, false)
	ops := []feishu.Operation{sendOp}
	if err := s.cardClient.Apply(ctx, ops); err != nil {
		log.Printf("team status card create failed (%s): %v", projectID, err)
		return err
	}
	if !s.isCurrentRenderGen(projectID, renderGen) {
		return nil
	}
	s.mu.Lock()
	if cur := s.projects[projectID]; cur != nil && cur.renderGen == renderGen {
		cur.lastHash = contentHash
		cur.lastFlushedAt = s.now()
	}
	s.mu.Unlock()
	msgID := strings.TrimSpace(ops[0].MessageID)
	if msgID == "" {
		return nil
	}
	if err := s.coord.store.UpdateProjectStatusCard(ctx, snap.Project.ID, msgID, now); err != nil {
		return err
	}
	if s.surfaceClient != nil && !topNoticeDisabled {
		if err := s.surfaceClient.PutTopNotice(ctx, snap.GatewayID, snap.Project.ChatID, msgID); err != nil {
			if isTopNoticePermissionOrOwnerError(err) {
				s.mu.Lock()
				st.topNoticeDisabled = true
				s.mu.Unlock()
				s.coord.notifyTopNoticePermissionDegraded(ctx, projectID)
			} else {
				log.Printf("team top_notice pin failed (%s): %v", projectID, err)
			}
		}
	}
	return nil
}

func (s *statusCardController) isDocTabDisabled(projectID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.projects[projectID]; st != nil {
		return st.docTabDisabled
	}
	return false
}

func (s *statusCardController) markDocTabDisabled(projectID string) {
	if s == nil || projectID == "" {
		return
	}
	s.mu.Lock()
	st := s.ensureProjectStateLocked(projectID)
	st.docTabDisabled = true
	s.mu.Unlock()
}

func (s *statusCardController) now() time.Time {
	if s != nil && s.coord != nil && s.coord.cfg.Now != nil {
		return s.coord.cfg.Now().UTC()
	}
	return time.Now().UTC()
}

// RecordRunPhase updates the coarse live phase displayed on the pinned status
// card when a carrier starts a new tool or reasoning item, and refreshes live-stall
// progress so actively streaming local or remote workers are not flagged stalled.
func (c *Coordinator) RecordRunPhase(runID, phase string) {
	if c == nil {
		return
	}
	runID = strings.TrimSpace(runID)
	phase = strings.TrimSpace(phase)
	if runID == "" || phase == "" {
		return
	}
	now := c.cfg.Now().UTC()
	var projectID, roleID string
	var changed bool
	c.mu.Lock()
	if handle := c.activeRuns[runID]; handle != nil {
		handle.lastEventAt = now
		handle.stalledWarn = false
		if handle.phase != phase {
			handle.phase = phase
			changed = true
		}
		handle.recentActions = appendCompactRecentAction(handle.recentActions, phase)
		projectID = handle.run.ProjectID
		roleID = handle.run.RoleID
	}
	c.mu.Unlock()
	if c.liveStall != nil && projectID != "" && roleID != "" {
		c.liveStall.RecordProgress(projectID, roleID)
	}
	if changed && projectID != "" {
		c.NotifyStatusCard(projectID, false)
	}
}

// SnapshotActiveRuns returns a point-in-time copy of active runs for a project.
func (c *Coordinator) SnapshotActiveRuns(projectID string) []ActiveRunSnapshot {
	if c == nil {
		return nil
	}
	projectID = strings.TrimSpace(projectID)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.cfg.Now().UTC()
	var out []ActiveRunSnapshot
	for _, h := range c.activeRuns {
		if h == nil || (projectID != "" && h.run.ProjectID != projectID) {
			continue
		}
		phase := strings.TrimSpace(h.phase)
		if phase == "" {
			phase = "处理中"
		}
		var recentCopy []string
		if len(h.recentActions) > 0 {
			recentCopy = append([]string(nil), h.recentActions...)
		}
		var silentFor time.Duration
		if !h.lastEventAt.IsZero() && now.After(h.lastEventAt) {
			silentFor = now.Sub(h.lastEventAt)
		}
		steerPending := !h.lastSteerSentAt.IsZero() && h.steerConsumedAt.Before(h.lastSteerSentAt)
		out = append(out, ActiveRunSnapshot{
			RunID:         h.run.ID,
			RoleID:        h.run.RoleID,
			TaskID:        h.run.TaskID,
			Phase:         phase,
			RecentActions: recentCopy,
			Compacting:    h.compacting,
			SteerPending:  steerPending,
			StallWarning:  h.stalledWarn,
			SilentFor:     silentFor,
			StartedAt:     h.startedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].RunID < out[j].RunID
	})
	return out
}

func (c *Coordinator) NotifyStatusCard(projectID string, immediate bool) {
	if c == nil || c.statusCard == nil {
		return
	}
	c.statusCard.Notify(projectID, immediate)
}

func (c *Coordinator) FlushStatusCardNow(ctx context.Context, projectID string) error {
	if c == nil || c.statusCard == nil {
		return nil
	}
	return c.statusCard.FlushProjectNow(ctx, projectID)
}

func (c *Coordinator) CloseStatusCard() {
	if c == nil || c.statusCard == nil {
		return
	}
	c.statusCard.Close()
}

// SyncProjectDocTab attaches or updates a published doc artifact as a Feishu
// group chat tab, degrading silently if permissions are absent or owner-restricted.
func (c *Coordinator) SyncProjectDocTab(ctx context.Context, project Project, fallbackGatewayID, title, docURL string) bool {
	if c == nil || c.store == nil || c.statusCard == nil {
		return false
	}
	surface := c.statusCard.surfaceClient
	if surface == nil || strings.TrimSpace(project.ChatID) == "" || strings.TrimSpace(docURL) == "" {
		return false
	}
	if c.statusCard.isDocTabDisabled(project.ID) {
		return false
	}
	gatewayID := strings.TrimSpace(fallbackGatewayID)
	if project.LeaderRoleID != "" {
		if leader, err := c.store.GetRole(ctx, project.LeaderRoleID); err == nil && strings.TrimSpace(leader.GatewayID) != "" {
			gatewayID = strings.TrimSpace(leader.GatewayID)
		}
	}
	if gatewayID == "" {
		return false
	}
	tabName := compactLine(title, 24)
	if tabName == "" {
		tabName = "项目文档"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if existingTabID := strings.TrimSpace(project.DocTabID); existingTabID != "" {
		if _, err := surface.UpdateDocChatTab(ctx, gatewayID, project.ChatID, existingTabID, tabName, docURL); err == nil {
			return true
		} else if isChatTabPermissionOrOwnerError(err) {
			c.statusCard.markDocTabDisabled(project.ID)
			return false
		}
	}
	created, err := surface.CreateDocChatTab(ctx, gatewayID, project.ChatID, tabName, docURL)
	if err != nil {
		if isChatTabPermissionOrOwnerError(err) {
			c.statusCard.markDocTabDisabled(project.ID)
		} else {
			log.Printf("team chat tab create failed (%s): %v", project.ID, err)
		}
		return false
	}
	if strings.TrimSpace(created.TabID) != "" {
		_ = c.store.UpdateProjectDocTabID(ctx, project.ID, strings.TrimSpace(created.TabID))
	}
	return true
}

func (c *Coordinator) loadProjectStatusSnapshot(ctx context.Context, projectID string, now time.Time) (ProjectStatusSnapshot, bool, error) {
	project, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ProjectStatusSnapshot{}, false, nil
		}
		return ProjectStatusSnapshot{}, false, err
	}
	if strings.TrimSpace(project.ChatID) == "" {
		return ProjectStatusSnapshot{}, false, nil
	}
	rolesSlice, err := c.store.ListRoles(ctx)
	if err != nil {
		return ProjectStatusSnapshot{}, false, err
	}
	roles := make(map[string]Role, len(rolesSlice))
	for _, r := range rolesSlice {
		roles[r.ID] = r
	}
	members, err := c.store.ListProjectMembers(ctx, project.ID)
	if err != nil {
		return ProjectStatusSnapshot{}, false, err
	}
	tasks, err := c.store.ListTasks(ctx, project.ID)
	if err != nil {
		return ProjectStatusSnapshot{}, false, err
	}
	decisions, err := c.store.ListPendingDecisions(ctx, project.ID)
	if err != nil {
		return ProjectStatusSnapshot{}, false, err
	}
	gatewayID := resolveStatusCardGateway(project, roles, members)
	if gatewayID == "" {
		return ProjectStatusSnapshot{}, false, nil
	}
	return ProjectStatusSnapshot{
		Project:     project,
		Roles:       roles,
		Members:     members,
		Tasks:       tasks,
		Decisions:   decisions,
		ActiveRuns:  c.SnapshotActiveRuns(project.ID),
		GatewayID:   gatewayID,
		GeneratedAt: now.UTC(),
	}, true, nil
}

func resolveStatusCardGateway(project Project, roles map[string]Role, members []ProjectMember) string {
	if project.LeaderRoleID != "" {
		if r, ok := roles[project.LeaderRoleID]; ok && strings.TrimSpace(r.GatewayID) != "" {
			return strings.TrimSpace(r.GatewayID)
		}
	}
	for _, m := range members {
		if m.Status != MemberActive {
			continue
		}
		if r, ok := roles[m.RoleID]; ok && strings.TrimSpace(r.GatewayID) != "" {
			return strings.TrimSpace(r.GatewayID)
		}
	}
	return ""
}

// BuildProjectStatusCardOperation renders the compact mobile-first pinned status
// card along with a timestamp-free content hash for change deduplication.
func BuildProjectStatusCardOperation(snap ProjectStatusSnapshot, asUpdate bool) (feishu.Operation, string) {
	now := snap.GeneratedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	projectName := strings.TrimSpace(snap.Project.Name)
	if projectName == "" {
		projectName = snap.Project.ID
	}
	surfaceID := groupSurfaceSessionID(snap.GatewayID, snap.Project.ChatID)

	activeMembers := make([]ProjectMember, 0, len(snap.Members))
	for _, m := range snap.Members {
		if m.Status == MemberActive {
			activeMembers = append(activeMembers, m)
		}
	}
	sort.Slice(activeMembers, func(i, j int) bool {
		ri, rj := snap.Roles[activeMembers[i].RoleID], snap.Roles[activeMembers[j].RoleID]
		li, lj := ri.ID == snap.Project.LeaderRoleID || ri.IsLeader, rj.ID == snap.Project.LeaderRoleID || rj.IsLeader
		if li != lj {
			return li
		}
		ni, nj := firstNonEmptyTrimmed(ri.Name, activeMembers[i].RoleID), firstNonEmptyTrimmed(rj.Name, activeMembers[j].RoleID)
		if ni != nj {
			return ni < nj
		}
		return activeMembers[i].RoleID < activeMembers[j].RoleID
	})

	memberLines, busyHeaderParts, busySlotCount := formatConcurrentMemberStatusLines(now, activeMembers, snap.Roles, snap.Tasks, snap.ActiveRuns)
	busyRoleSet := map[string]bool{}
	for _, r := range snap.ActiveRuns {
		busyRoleSet[r.RoleID] = true
	}

	var openTasks []Task
	doneCount, canceledCount := 0, 0
	for _, t := range snap.Tasks {
		switch t.Status {
		case TaskDone:
			doneCount++
		case TaskCanceled:
			canceledCount++
		default:
			openTasks = append(openTasks, t)
		}
	}
	sort.Slice(openTasks, func(i, j int) bool {
		if openTasks[i].TaskNumber != openTasks[j].TaskNumber {
			return openTasks[i].TaskNumber < openTasks[j].TaskNumber
		}
		return openTasks[i].ID < openTasks[j].ID
	})
	activeTaskTotal := len(snap.Tasks) - canceledCount

	var blockingDecisions []HumanDecision
	for _, d := range snap.Decisions {
		if strings.TrimSpace(d.DecisionKind) != "artifact_review" {
			blockingDecisions = append(blockingDecisions, d)
		}
	}

	var title, theme, stateLabel string
	switch {
	case len(blockingDecisions) > 0:
		title = fmt.Sprintf("🟡 待你拍板 (%d) · %s", len(blockingDecisions), projectName)
		theme = "warn"
		stateLabel = "待你拍板"
	case snap.Project.Status == ProjectPaused:
		title = fmt.Sprintf("⏸ 团队已暂停 · %s", projectName)
		theme = "warn"
		stateLabel = "已暂停"
	case len(busyHeaderParts) > 0:
		if activeTaskTotal > 0 {
			title = fmt.Sprintf("🟢 %s · 任务 %d/%d", strings.Join(busyHeaderParts, " / "), doneCount, activeTaskTotal)
		} else {
			title = fmt.Sprintf("🟢 %s", strings.Join(busyHeaderParts, " / "))
		}
		theme = "info"
		stateLabel = "协作执行中"
	default:
		if doneCount > 0 {
			title = fmt.Sprintf("✅ 团队空闲 · 已完成 %d 项 · %s", doneCount, projectName)
		} else {
			title = fmt.Sprintf("✅ 团队就绪 · %s", projectName)
		}
		theme = "success"
		stateLabel = "空闲待命"
	}
	busySummary := fmt.Sprintf("%d/%d 成员工作中", len(busyRoleSet), len(activeMembers))
	if busySlotCount > len(busyRoleSet) {
		busySummary = fmt.Sprintf("%d/%d 成员工作中 (%d 个并发槽位)", len(busyRoleSet), len(activeMembers), busySlotCount)
	}
	subtitle := fmt.Sprintf("%s · %s · %d 个未完成任务", stateLabel, busySummary, len(openTasks))
	if len(blockingDecisions) == 0 && snap.Project.Status != ProjectPaused && len(busyHeaderParts) > 0 {
		subtitle, theme = decorateStatusCardStallIndicator(subtitle, theme, snap.ActiveRuns)
	}

	var bodySections []string
	if len(memberLines) > 0 {
		bodySections = append(bodySections, "**成员实时态**\n"+strings.Join(memberLines, "\n"))
	} else {
		bodySections = append(bodySections, "**成员实时态**\n- 暂无活跃成员，请在后台配置或拉入机器人")
	}

	if len(openTasks) > 0 {
		var taskLines []string
		limit := minInt(len(openTasks), 5)
		for i := 0; i < limit; i++ {
			t := openTasks[i]
			ownerLabel := "待认领"
			if t.OwnerRoleID != "" {
				ownerLabel = firstNonEmptyTrimmed(snap.Roles[t.OwnerRoleID].Name, t.OwnerRoleID)
			}
			taskLines = append(taskLines, fmt.Sprintf("- #%d %s · %s · %s", t.TaskNumber, compactLine(t.Title, 28), taskStatusDisplay(t.Status), ownerLabel))
		}
		if len(openTasks) > limit {
			taskLines = append(taskLines, fmt.Sprintf("- …另 %d 项，群里发 `/tasks` 查看全部", len(openTasks)-limit))
		}
		bodySections = append(bodySections, "**活跃任务**\n"+strings.Join(taskLines, "\n"))
	}

	if len(blockingDecisions) > 0 {
		var decLines []string
		limit := minInt(len(blockingDecisions), 3)
		for i := 0; i < limit; i++ {
			d := blockingDecisions[i]
			requester := firstNonEmptyTrimmed(snap.Roles[d.RequestedByRoleID].Name, d.RequestedByRoleID)
			if requester != "" {
				decLines = append(decLines, fmt.Sprintf("- %s（%s）", compactLine(d.Question, 36), requester))
			} else {
				decLines = append(decLines, fmt.Sprintf("- %s", compactLine(d.Question, 40)))
			}
		}
		if len(blockingDecisions) > limit {
			decLines = append(decLines, fmt.Sprintf("- …另 %d 项待拍板", len(blockingDecisions)-limit))
		}
		bodySections = append(bodySections, "**待你拍板**\n"+strings.Join(decLines, "\n"))
	}

	stableBody := strings.Join(bodySections, "\n\n")
	hashSum := sha256.Sum256([]byte(title + "\n" + subtitle + "\n" + stableBody))
	contentHash := hex.EncodeToString(hashSum[:8])

	localTime := now.In(time.Local).Format("15:04:05")
	fullBody := stableBody + fmt.Sprintf("\n\n更新时间：%s · `/status` `/tasks` 查看详情", localTime)

	secondOp, secondLabel, secondType := "pause", "暂停团队", "danger"
	if snap.Project.Status == ProjectPaused {
		secondOp, secondLabel, secondType = "resume", "恢复团队", "primary"
	}
	buttons := []map[string]any{
		statusControlButton(snap.Project.ID, "refresh", "刷新", "default", surfaceID),
		statusControlButton(snap.Project.ID, secondOp, secondLabel, secondType, surfaceID),
	}
	var elements []map[string]any
	if group := cardkit.ButtonGroupElement(buttons); len(group) > 0 {
		elements = append(elements, group)
	}

	kind := feishu.OperationSendCard
	msgID := ""
	if asUpdate {
		kind = feishu.OperationUpdateCard
		msgID = strings.TrimSpace(snap.Project.StatusCardMsgID)
	}
	return feishu.Operation{
		Kind:             kind,
		GatewayID:        snap.GatewayID,
		SurfaceSessionID: surfaceID,
		ReceiveID:        snap.Project.ChatID,
		ReceiveIDType:    "chat_id",
		ChatID:           snap.Project.ChatID,
		MessageID:        msgID,
		CardTitle:        title,
		CardSubtitle:     subtitle,
		CardBody:         fullBody,
		CardThemeKey:     theme,
		CardElements:     elements,
		CardUpdateMulti:  true,
	}, contentHash
}

func statusControlButton(projectID, op, label, btnType, surfaceID string) map[string]any {
	return map[string]any{
		"tag":  "button",
		"type": btnType,
		"text": cardkit.PlainText(label),
		"behaviors": []map[string]any{{
			"type": "callback",
			"value": map[string]any{
				frontstagecontract.CardActionPayloadKeyKind:             frontstagecontract.CardActionKindTeamStatusControl,
				frontstagecontract.CardActionPayloadKeyTargetValue:      projectID,
				frontstagecontract.CardActionPayloadKeyActionArg:        op,
				frontstagecontract.CardActionPayloadKeySurfaceSessionID: surfaceID,
			},
		}},
	}
}

func rememberHumanOwner(ctx context.Context, store *Store, project *Project, actorUserID string) {
	if store == nil || project == nil || project.ID == "" {
		return
	}
	openID := strings.TrimSpace(actorUserID)
	if !strings.HasPrefix(openID, "ou_") || openID == project.OwnerOpenID {
		return
	}
	if err := store.UpdateProjectOwnerOpenID(ctx, project.ID, openID); err == nil {
		project.OwnerOpenID = openID
	}
}

func (g *GroupIngress) handleStatusControlAction(ctx context.Context, action control.Action) *feishu.ActionResult {
	if g == nil || g.store == nil || g.coord == nil || action.TeamStatusControl == nil {
		return nil
	}
	projectID := strings.TrimSpace(action.TeamStatusControl.ProjectID)
	var (
		project Project
		err     error
	)
	if projectID != "" {
		project, err = g.store.GetProject(ctx, projectID)
	}
	if err != nil && strings.TrimSpace(action.ChatID) != "" {
		project, err = g.store.GetProjectByChatID(ctx, action.ChatID)
	}
	if err != nil || project.ID == "" {
		return nil
	}
	if clickedMsgID := strings.TrimSpace(action.MessageID); clickedMsgID != "" && strings.TrimSpace(project.StatusCardMsgID) != "" &&
		clickedMsgID != strings.TrimSpace(project.StatusCardMsgID) {
		expiredOp := feishu.Operation{
			Kind:             feishu.OperationUpdateCard,
			GatewayID:        strings.TrimSpace(action.GatewayID),
			SurfaceSessionID: strings.TrimSpace(action.SurfaceSessionID),
			ReceiveID:        project.ChatID,
			ReceiveIDType:    "chat_id",
			ChatID:           project.ChatID,
			MessageID:        clickedMsgID,
			CardTitle:        "📊 团队状态卡（已过期）",
			CardSubtitle:     "该状态卡已过期",
			CardBody:         "群内已有更新的置顶状态卡，请使用最新状态卡操作。",
			CardThemeKey:     "info",
			CardUpdateMulti:  true,
		}
		return &feishu.ActionResult{ReplaceCurrentCard: &expiredOp}
	}
	rememberHumanOwner(ctx, g.store, &project, action.ActorUserID)

	switch strings.TrimSpace(action.TeamStatusControl.Operation) {
	case "pause":
		// Mark paused synchronously so ReplaceCurrentCard immediately flips button
		// state within Feishu's 3s callback budget, then drain active runs async.
		if epoch, pErr := g.coord.BeginPauseProject(ctx, project.ID); pErr == nil {
			go func(pid string, ep uint64) {
				bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = g.coord.DrainPausedProject(bgCtx, pid, ep)
			}(project.ID, epoch)
		}
	case "resume":
		_ = g.coord.ResumeProject(ctx, project.ID)
	case "refresh":
		_ = g.coord.RetryPinStatusCard(ctx, project.ID, true)
	default:
		return nil
	}

	now := time.Now().UTC()
	if g.coord.cfg.Now != nil {
		now = g.coord.cfg.Now().UTC()
	}
	snap, ok, err := g.coord.loadProjectStatusSnapshot(ctx, project.ID, now)
	if err != nil || !ok {
		return nil
	}
	if gw := strings.TrimSpace(action.GatewayID); gw != "" {
		snap.GatewayID = gw
	}
	cardOp, contentHash := BuildProjectStatusCardOperation(snap, false)
	if gw := strings.TrimSpace(action.SurfaceSessionID); gw != "" {
		cardOp.SurfaceSessionID = gw
	}
	if g.coord.statusCard != nil {
		g.coord.statusCard.RecordRenderedHash(project.ID, contentHash)
	}
	return &feishu.ActionResult{ReplaceCurrentCard: &cardOp}
}

func formatCompactDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	secs := int(d.Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	hours := mins / 60
	remMins := mins % 60
	if remMins == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh%dm", hours, remMins)
}

func isTopNoticePermissionOrOwnerError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := feishu.ExtractPermissionGap(err); ok {
		return true
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		if apiErr.Code == 99991672 || apiErr.Code == 232014 {
			return true
		}
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "99991672") ||
		strings.Contains(lower, "232014") ||
		strings.Contains(lower, "only the group owner") ||
		strings.Contains(lower, "only chat owner")
}

func isChatTabPermissionOrOwnerError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := feishu.ExtractPermissionGap(err); ok {
		return true
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		if apiErr.Code == 99991672 || apiErr.Code == 232033 || apiErr.Code == 232014 {
			return true
		}
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "99991672") ||
		strings.Contains(lower, "232033") ||
		strings.Contains(lower, "232014") ||
		strings.Contains(lower, "only the group owner") ||
		strings.Contains(lower, "only chat owner")
}

func isCardPatchExpiredOrMissing(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		switch apiErr.Code {
		case 230072, 230011, 230002, 230001, 200001:
			return true
		}
		if apiErr.StatusCode == http.StatusNotFound {
			return true
		}
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "230072") ||
		strings.Contains(lower, "230011") ||
		strings.Contains(lower, "230002") ||
		strings.Contains(lower, "230001") ||
		strings.Contains(lower, "expired") ||
		strings.Contains(lower, "withdrawn") ||
		strings.Contains(lower, "recalled")
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
