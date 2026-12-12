package team

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

const (
	defaultTeamCardPreviewTimeout      = 10 * time.Second
	defaultTeamCardSecondChanceTimeout = 25 * time.Second
	defaultTeamCardApplyTimeout        = 15 * time.Second
	minTeamCardApplyReserve            = 5 * time.Second
)

// RemotePreviewStager fetches remote node preview files into an isolated Hub staging directory.
type RemotePreviewStager func(ctx context.Context, nodeID, remoteBaseDir, body string) (stagedDir, stagedBody string, cleanup func(), err error)

// ExchangeMediaResolver materializes an `exchange://` URI onto Hub temporary disk for Feishu IM upload.
type ExchangeMediaResolver func(ctx context.Context, exchangeURI string) (tempLocalPath string, cleanup func(), err error)

// FeishuOutboxPreviewOptions configures local file/doc preview rewriting and
// CardKit markdown safety formatting for outbound team cards.
type FeishuOutboxPreviewOptions struct {
	Previewer               previewpkg.FinalBlockPreviewService
	RemotePreviewStager     RemotePreviewStager
	ExchangeMediaResolver   ExchangeMediaResolver
	ExchangePreviewResolver ExchangePreviewResolver
	Store                   *Store
	Workspaces              *WorkspaceManager
	PreviewTimeout          time.Duration
	SecondChanceTimeout     time.Duration
	ApplyTimeout            time.Duration
}

// ConfigureCardPreview attaches single-chat preview/Drive-upload rewriting and
// async second-chance patching to FeishuOutboxSender.
func (s *FeishuOutboxSender) ConfigureCardPreview(opts FeishuOutboxPreviewOptions) *FeishuOutboxSender {
	if s == nil {
		return nil
	}
	s.previewer = opts.Previewer
	s.remotePreviewStager = opts.RemotePreviewStager
	s.exchangeMediaResolver = opts.ExchangeMediaResolver
	s.exchangePreviewResolver = opts.ExchangePreviewResolver
	s.store = opts.Store
	s.workspaces = opts.Workspaces
	s.previewTimeout = opts.PreviewTimeout
	s.secondChanceTimeout = opts.SecondChanceTimeout
	s.applyTimeout = opts.ApplyTimeout
	return s
}

type teamCardPreviewPreparation struct {
	rawBody           string
	sentBody          string
	previewReq        previewpkg.FinalBlockPreviewRequest
	rewriteErr        error
	decisionID        string
	workroomTaskID    string
	exchangeProjectID string
}

func (p teamCardPreviewPreparation) shouldScheduleSecondChance(op feishu.Operation, externalMsgID string) bool {
	if op.Kind != feishu.OperationSendCard || strings.TrimSpace(externalMsgID) == "" {
		return false
	}
	if p.rewriteErr == nil || previewpkg.IsDriveAccessDeniedError(p.rewriteErr) {
		return false
	}
	if strings.TrimSpace(p.workroomTaskID) != "" {
		return false
	}
	return strings.TrimSpace(p.rawBody) != ""
}

func (s *FeishuOutboxSender) prepareCardBodyForSend(ctx context.Context, item OutboxItem, op *feishu.Operation) teamCardPreviewPreparation {
	if op == nil {
		return teamCardPreviewPreparation{}
	}
	rawBody := op.CardBody
	if strings.TrimSpace(rawBody) == "" {
		return teamCardPreviewPreparation{}
	}
	var payload outboxCardPayload
	_ = json.Unmarshal([]byte(item.PayloadJSON), &payload)

	rewrittenBody := rawBody
	exchangeProjectID := ""
	var (
		previewReq previewpkg.FinalBlockPreviewRequest
		rewriteErr error
	)
	if s.previewer != nil || s.remotePreviewStager != nil || s.exchangePreviewResolver != nil {
		actorUserID, threadCWD, workspaceRoot, extraRoots := resolveTeamCardPreviewContext(ctx, s.store, s.workspaces, item, payload)
		if exchangeProjectID == "" && s.store != nil && strings.TrimSpace(item.ChatID) != "" {
			if proj, pErr := s.store.GetProjectByChatID(ctx, item.ChatID); pErr == nil {
				exchangeProjectID = strings.TrimSpace(proj.ID)
			}
		}
		budget := teamCardPreviewBudget(ctx, s.previewTimeout)
		previewCtx, cancel := context.WithTimeout(ctx, budget)

		blockText := rawBody
		cleanupRemote := func() {}
		remoteNodeID, remoteBaseDir := resolveTeamCardRemoteTarget(ctx, s.store, item, payload)
		if remoteNodeID != "" && remoteNodeID != LocalNodeID {
			if s.remotePreviewStager != nil {
				stagedDir, stagedBody, cl, stageErr := s.remotePreviewStager(previewCtx, remoteNodeID, remoteBaseDir, rawBody)
				if cl != nil {
					cleanupRemote = cl
				}
				if stageErr == nil {
					if strings.TrimSpace(stagedBody) != "" {
						blockText = stagedBody
						rewrittenBody = stagedBody
					}
					if strings.TrimSpace(stagedDir) != "" {
						threadCWD = stagedDir
						if strings.TrimSpace(workspaceRoot) == "" {
							workspaceRoot = stagedDir
						}
						extraRoots = append([]string{stagedDir}, extraRoots...)
					}
				}
			} else if strings.TrimSpace(remoteBaseDir) != "" {
				workspaceRoot = strings.TrimSpace(remoteBaseDir)
				threadCWD = strings.TrimSpace(remoteBaseDir)
				extraRoots = nil
			}
		}

		previewReq = previewpkg.FinalBlockPreviewRequest{
			GatewayID:        op.GatewayID,
			SurfaceSessionID: op.SurfaceSessionID,
			ChatID:           op.ChatID,
			ActorUserID:      actorUserID,
			NodeID:           remoteNodeID,
			WorkspaceRoot:    workspaceRoot,
			ThreadCWD:        threadCWD,
			ExtraRoots:       extraRoots,
			PreviewGrantKey:  teamCardPreviewGrantKey(item, rawBody),
			Block: render.Block{
				Kind:  render.BlockAssistantMarkdown,
				Final: true,
				Text:  blockText,
			},
		}
		if s.exchangePreviewResolver != nil {
			if exRewritten, exChanged, exErr := rewriteExchangeLinksInCard(previewCtx, rewrittenBody, exchangeProjectID, previewReq, s.exchangePreviewResolver); exErr != nil {
				log.Printf(
					"team card exchange preview rewrite failed (continuing): outbox=%s gateway=%s chat=%s err=%v",
					strings.TrimSpace(item.ID),
					strings.TrimSpace(op.GatewayID),
					strings.TrimSpace(op.ChatID),
					exErr,
				)
				if exChanged && strings.TrimSpace(exRewritten) != "" {
					rewrittenBody = exRewritten
				}
				rewriteErr = exErr
			} else if exChanged && strings.TrimSpace(exRewritten) != "" {
				rewrittenBody = exRewritten
			}
		}
		if s.previewer != nil {
			finalPreviewReq := previewReq
			finalPreviewReq.Block.Text = rewrittenBody
			result, err := s.previewer.RewriteFinalBlock(previewCtx, finalPreviewReq)
			if strings.TrimSpace(result.Block.Text) != "" {
				rewrittenBody = result.Block.Text
			}
			if err != nil {
				rewriteErr = err
				log.Printf(
					"team card preview rewrite failed (continuing without full preview rewrite): outbox=%s gateway=%s chat=%s err=%v",
					strings.TrimSpace(item.ID),
					strings.TrimSpace(op.GatewayID),
					strings.TrimSpace(op.ChatID),
					err,
				)
			}
		}
		cleanupRemote()
		cancel()
	}

	op.CardBody = feishu.FormatFinalCardMarkdown(rewrittenBody)
	return teamCardPreviewPreparation{
		rawBody:           rawBody,
		sentBody:          op.CardBody,
		previewReq:        previewReq,
		rewriteErr:        rewriteErr,
		decisionID:        strings.TrimSpace(payload.DecisionID),
		workroomTaskID:    strings.TrimSpace(payload.WorkroomTaskID),
		exchangeProjectID: exchangeProjectID,
	}
}

func (s *FeishuOutboxSender) runSecondChanceCardPreviewPatch(prep teamCardPreviewPreparation, op feishu.Operation, externalMsgID string) {
	if s == nil || s.client == nil || (s.previewer == nil && s.exchangePreviewResolver == nil) || strings.TrimSpace(externalMsgID) == "" {
		return
	}
	secondTimeout := s.secondChanceTimeout
	if secondTimeout <= 0 {
		secondTimeout = defaultTeamCardSecondChanceTimeout
	}
	previewCtx, cancelPreview := context.WithTimeout(context.Background(), secondTimeout)
	defer cancelPreview()

	nextText := strings.TrimSpace(prep.previewReq.Block.Text)
	if nextText == "" {
		nextText = prep.rawBody
	}
	var err error
	if s.exchangePreviewResolver != nil {
		if exRewritten, exChanged, exErr := rewriteExchangeLinksInCard(previewCtx, nextText, prep.exchangeProjectID, prep.previewReq, s.exchangePreviewResolver); exChanged && strings.TrimSpace(exRewritten) != "" {
			nextText = exRewritten
		} else if exErr != nil {
			err = exErr
		}
	}
	if s.previewer != nil {
		retryReq := prep.previewReq
		retryReq.Block.Text = nextText
		result, rErr := s.previewer.RewriteFinalBlock(previewCtx, retryReq)
		if rErr != nil {
			err = rErr
		}
		if strings.TrimSpace(result.Block.Text) != "" {
			nextText = result.Block.Text
		}
	}

	nextRaw := strings.TrimSpace(nextText)
	if nextRaw == "" {
		if err != nil {
			log.Printf("team card second-chance preview rewrite failed: gateway=%s chat=%s message=%s err=%v", op.GatewayID, op.ChatID, externalMsgID, err)
		}
		return
	}
	formattedNext := feishu.FormatFinalCardMarkdown(nextText)
	if formattedNext == prep.sentBody {
		return
	}
	if err != nil && nextRaw == strings.TrimSpace(prep.rawBody) {
		log.Printf("team card second-chance preview rewrite failed: gateway=%s chat=%s message=%s err=%v", op.GatewayID, op.ChatID, externalMsgID, err)
		return
	}

	applyTimeout := s.applyTimeout
	if applyTimeout <= 0 {
		applyTimeout = defaultTeamCardApplyTimeout
	}
	if prep.decisionID != "" && s.store != nil {
		checkCtx, cancelCheck := context.WithTimeout(context.Background(), applyTimeout)
		dec, decErr := s.store.GetDecision(checkCtx, prep.decisionID)
		cancelCheck()
		if decErr != nil || dec.Status != DecisionPending {
			return
		}
	}

	patchOp := feishu.CloneOperationForCardMutation(op)
	patchOp.Kind = feishu.OperationUpdateCard
	patchOp.MessageID = strings.TrimSpace(externalMsgID)
	patchOp.ReplyToMessageID = ""
	patchOp.ReplyInThread = false
	patchOp.CardBody = formattedNext

	applyCtx, cancelApply := context.WithTimeout(context.Background(), applyTimeout)
	applyErr := s.client.Apply(applyCtx, []feishu.Operation{patchOp})
	cancelApply()
	if applyErr != nil {
		log.Printf("team card second-chance patch failed: gateway=%s chat=%s message=%s err=%v", op.GatewayID, op.ChatID, externalMsgID, applyErr)
		return
	}
	if prep.decisionID != "" && s.store != nil {
		recheckCtx, cancelRecheck := context.WithTimeout(context.Background(), applyTimeout)
		dec, decErr := s.store.GetDecision(recheckCtx, prep.decisionID)
		cancelRecheck()
		if decErr == nil && dec.Status != DecisionPending {
			sealOp := BuildResolvedDecisionCardOperation(DecisionCardSpec{
				GatewayID:        op.GatewayID,
				SurfaceSessionID: op.SurfaceSessionID,
				ChatID:           op.ChatID,
				MessageID:        strings.TrimSpace(externalMsgID),
				DecisionID:       dec.ID,
				DecisionKind:     dec.DecisionKind,
				Question:         dec.Question,
				Context:          dec.Context,
				TaskID:           dec.TaskID,
			}, dec.Decision, dec.DecidedBy, true)
			sealCtx, cancelSeal := context.WithTimeout(context.Background(), applyTimeout)
			_ = s.client.Apply(sealCtx, []feishu.Operation{sealOp})
			cancelSeal()
		}
	}
}

func resolveTeamCardPreviewContext(
	ctx context.Context,
	store *Store,
	workspaces *WorkspaceManager,
	item OutboxItem,
	payload outboxCardPayload,
) (actorUserID, threadCWD, workspaceRoot string, extraRoots []string) {
	actorUserID = validFeishuOpenID(payload.MentionOpenID)
	if store == nil || strings.TrimSpace(item.ChatID) == "" {
		return actorUserID, "", "", nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	project, err := store.GetProjectByChatID(ctx, item.ChatID)
	if err != nil {
		return actorUserID, "", "", nil
	}
	if actorUserID == "" {
		actorUserID = validFeishuOpenID(project.OwnerOpenID)
	}

	primaryRoleID := firstNonEmptyTrimmed(payload.RoleID, payload.OwnerRoleID)
	if primaryRoleID == "" && strings.TrimSpace(item.GatewayID) != "" {
		if role, rErr := store.GetRoleByGatewayID(ctx, item.GatewayID); rErr == nil {
			primaryRoleID = strings.TrimSpace(role.ID)
		}
	}
	primaryTaskID := firstNonEmptyTrimmed(payload.TaskID, payload.WorkroomTaskID)

	tasks, _ := store.ListTasks(ctx, project.ID)
	members, _ := store.ListProjectMembers(ctx, project.ID)
	rolesList, _ := store.ListRoles(ctx)
	rolesByID := make(map[string]Role, len(rolesList))
	for _, r := range rolesList {
		rolesByID[r.ID] = r
	}
	membersByRole := make(map[string]ProjectMember, len(members))
	for _, m := range members {
		membersByRole[m.RoleID] = m
	}

	stateDir := ""
	if workspaces != nil {
		stateDir = strings.TrimSpace(workspaces.StateDir())
	}
	projToken := sanitizePathToken(project.ID, "project")

	seen := map[string]bool{}
	roots := make([]string, 0, 8)
	addRoot := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		if seen[clean] || !isExistingDir(clean) {
			return
		}
		seen[clean] = true
		roots = append(roots, clean)
	}
	addTaskRoots := func(t Task) {
		if NormalizeNodeID(t.AssignedNodeID) == LocalNodeID {
			addRoot(t.WorktreePath)
		}
		if stateDir == "" || t.ID == "" {
			return
		}
		taskToken := sanitizePathToken(t.ID, "task")
		if t.TaskNumber > 0 {
			taskToken = fmt.Sprintf("task-%d", t.TaskNumber)
		}
		addRoot(filepath.Join(stateDir, "team-workspaces", projToken, taskToken))
		addRoot(filepath.Join(stateDir, "team-worktrees", projToken, taskToken))
	}
	addRoleRoots := func(roleID string, member *ProjectMember) {
		if member != nil && NormalizeNodeID(member.SessionNodeID) == LocalNodeID {
			addRoot(member.WorktreePath)
		}
		roleID = strings.TrimSpace(roleID)
		if stateDir == "" || roleID == "" {
			return
		}
		roleToken := sanitizePathToken(roleID, "role")
		addRoot(filepath.Join(stateDir, "team-workspaces", projToken, roleToken))
		addRoot(filepath.Join(stateDir, "team-worktrees", projToken, roleToken))
	}

	var primaryTask *Task
	if primaryTaskID != "" {
		for i := range tasks {
			if tasks[i].ID == primaryTaskID {
				primaryTask = &tasks[i]
				break
			}
		}
		if primaryTask != nil {
			addTaskRoots(*primaryTask)
		}
	}

	if primaryRoleID != "" {
		var mPtr *ProjectMember
		if m, ok := membersByRole[primaryRoleID]; ok {
			mPtr = &m
		}
		addRoleRoots(primaryRoleID, mPtr)
	}

	if primaryTask != nil && strings.TrimSpace(primaryTask.OwnerRoleID) != "" && primaryTask.OwnerRoleID != primaryRoleID {
		var mPtr *ProjectMember
		if m, ok := membersByRole[primaryTask.OwnerRoleID]; ok {
			mPtr = &m
		}
		addRoleRoots(primaryTask.OwnerRoleID, mPtr)
	}

	projectWS := ""
	if NormalizeNodeID(project.PrimaryWorkspaceNodeID) == LocalNodeID {
		if cand := strings.TrimSpace(project.WorkspaceRoot); cand != "" && isExistingDir(cand) {
			projectWS = filepath.Clean(cand)
		}
	}
	addRoot(projectWS)

	remainingTasks := make([]Task, 0, len(tasks))
	for _, t := range tasks {
		if primaryTask != nil && t.ID == primaryTask.ID {
			continue
		}
		remainingTasks = append(remainingTasks, t)
	}
	sort.Slice(remainingTasks, func(i, j int) bool {
		if !remainingTasks[i].UpdatedAt.Equal(remainingTasks[j].UpdatedAt) {
			return remainingTasks[i].UpdatedAt.After(remainingTasks[j].UpdatedAt)
		}
		if remainingTasks[i].TaskNumber != remainingTasks[j].TaskNumber {
			return remainingTasks[i].TaskNumber < remainingTasks[j].TaskNumber
		}
		return remainingTasks[i].ID < remainingTasks[j].ID
	})
	for _, t := range remainingTasks {
		addTaskRoots(t)
	}

	remainingMembers := make([]ProjectMember, 0, len(members))
	for _, m := range members {
		if m.Status != MemberActive || m.RoleID == primaryRoleID {
			continue
		}
		remainingMembers = append(remainingMembers, m)
	}
	sort.Slice(remainingMembers, func(i, j int) bool {
		ri, rj := rolesByID[remainingMembers[i].RoleID], rolesByID[remainingMembers[j].RoleID]
		li, lj := ri.ID == project.LeaderRoleID || ri.IsLeader, rj.ID == project.LeaderRoleID || rj.IsLeader
		if li != lj {
			return !li
		}
		return remainingMembers[i].RoleID < remainingMembers[j].RoleID
	})
	for _, m := range remainingMembers {
		mc := m
		addRoleRoots(m.RoleID, &mc)
	}

	if stateDir != "" {
		addRoot(filepath.Join(stateDir, "team-workspaces", projToken))
		addRoot(filepath.Join(stateDir, "team-worktrees", projToken))
	}

	if len(roots) == 0 {
		return actorUserID, "", "", nil
	}
	threadCWD = roots[0]
	if projectWS != "" && projectWS != threadCWD {
		workspaceRoot = projectWS
		for _, r := range roots[1:] {
			if r == workspaceRoot {
				continue
			}
			extraRoots = append(extraRoots, r)
		}
	} else if len(roots) > 1 {
		workspaceRoot = roots[1]
		extraRoots = append(extraRoots, roots[2:]...)
	}
	return actorUserID, threadCWD, workspaceRoot, extraRoots
}

func teamCardPreviewGrantKey(item OutboxItem, rawBody string) string {
	if id := strings.TrimSpace(item.ID); id != "" {
		return "team|outbox|" + id
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(item.GatewayID) + "|" + strings.TrimSpace(item.ChatID) + "|" + strings.TrimSpace(rawBody)))
	return "team|outbox|fallback|" + hex.EncodeToString(sum[:8])
}

func teamCardPreviewBudget(ctx context.Context, configured time.Duration) time.Duration {
	budget := configured
	if budget <= 0 {
		budget = defaultTeamCardPreviewTimeout
	}
	if ctx == nil {
		return budget
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return budget
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return 500 * time.Millisecond
	}
	if remaining > minTeamCardApplyReserve+time.Second {
		if capBudget := remaining - minTeamCardApplyReserve; capBudget < budget {
			return capBudget
		}
		return budget
	}
	if remaining > 500*time.Millisecond {
		if capBudget := remaining / 2; capBudget < budget {
			return capBudget
		}
	}
	return budget
}

func isExistingDir(dir string) bool {
	info, err := os.Stat(strings.TrimSpace(dir))
	return err == nil && info.IsDir()
}

func resolveTeamCardRemoteTarget(ctx context.Context, store *Store, item OutboxItem, payload outboxCardPayload) (nodeID, baseDir string) {
	if store == nil {
		return "", ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	primaryRoleID := firstNonEmptyTrimmed(payload.RoleID, payload.OwnerRoleID)
	if primaryRoleID == "" && strings.TrimSpace(item.GatewayID) != "" {
		if role, err := store.GetRoleByGatewayID(ctx, item.GatewayID); err == nil {
			primaryRoleID = strings.TrimSpace(role.ID)
		}
	}
	primaryTaskID := firstNonEmptyTrimmed(payload.TaskID, payload.WorkroomTaskID)
	var proj Project
	hasProj := false
	if strings.TrimSpace(item.ChatID) != "" {
		if p, err := store.GetProjectByChatID(ctx, item.ChatID); err == nil {
			proj = p
			hasProj = true
		}
	}
	if primaryTaskID != "" {
		if t, err := store.GetTask(ctx, primaryTaskID); err == nil {
			if nid := NormalizeNodeID(t.AssignedNodeID); nid != LocalNodeID {
				baseDir = strings.TrimSpace(t.WorktreePath)
				if baseDir == "" && hasProj && NormalizeNodeID(proj.PrimaryWorkspaceNodeID) == nid {
					baseDir = strings.TrimSpace(proj.WorkspaceRoot)
				}
				return nid, baseDir
			}
			if primaryRoleID == "" {
				primaryRoleID = strings.TrimSpace(t.OwnerRoleID)
			}
		}
	}
	if primaryRoleID != "" {
		if role, err := store.GetRole(ctx, primaryRoleID); err == nil {
			if nid := NormalizeNodeID(role.NodeID); nid != LocalNodeID {
				if hasProj {
					if m, mErr := store.GetProjectMember(ctx, proj.ID, role.ID); mErr == nil && strings.TrimSpace(m.WorktreePath) != "" {
						baseDir = strings.TrimSpace(m.WorktreePath)
					} else if NormalizeNodeID(proj.PrimaryWorkspaceNodeID) == nid {
						baseDir = strings.TrimSpace(proj.WorkspaceRoot)
					}
				}
				return nid, baseDir
			}
		}
	}
	if hasProj {
		if nid := NormalizeNodeID(proj.PrimaryWorkspaceNodeID); nid != LocalNodeID {
			return nid, strings.TrimSpace(proj.WorkspaceRoot)
		}
	}
	return "", ""
}
