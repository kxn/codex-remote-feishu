package daemon

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

var _ team.WarmCarrierController = (*TeamCarrierRuntime)(nil)
var _ team.WarmTaskCarrierController = (*TeamCarrierRuntime)(nil)
var _ team.BusySteerController = (*TeamCarrierRuntime)(nil)
var _ team.TaskAwareSteerController = (*TeamCarrierRuntime)(nil)

const maxAssistantTextBufferBytes = 4096

func defaultWarmIdleTTLMap() map[agentproto.Backend]time.Duration {
	return map[agentproto.Backend]time.Duration{
		agentproto.BackendCodex:       4 * time.Minute,
		agentproto.BackendClaude:      4 * time.Minute,
		agentproto.BackendOpenCode:    2 * time.Minute,
		agentproto.BackendAntigravity: 3 * time.Minute,
		agentproto.BackendDeepSeek:    3 * time.Minute,
	}
}

func warmRoleKey(projectID, roleID string) string {
	return strings.TrimSpace(projectID) + "::" + strings.TrimSpace(roleID)
}

func warmSlotKey(projectID, roleID, taskID string, taskIsolated bool) string {
	base := warmRoleKey(projectID, roleID)
	if taskIsolated && strings.TrimSpace(taskID) != "" {
		return base + "::" + strings.TrimSpace(taskID)
	}
	return base
}

func (r *TeamCarrierRuntime) deleteIdleSlotIfMatchedLocked(slot *teamCarrierSlot) {
	if r == nil || r.idleSlots == nil || slot == nil {
		return
	}
	key := warmSlotKey(slot.projectID, slot.roleID, slot.taskID, slot.taskIsolated)
	if r.idleSlots[key] == slot {
		delete(r.idleSlots, key)
	}
}

func (r *TeamCarrierRuntime) SetWarmIdleTTL(backend agentproto.Backend, ttl time.Duration) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.warmIdleTTL == nil {
		r.warmIdleTTL = defaultWarmIdleTTLMap()
	}
	r.warmIdleTTL[backend] = ttl
	r.mu.Unlock()
}

func (r *TeamCarrierRuntime) warmTTLForBackendLocked(backend agentproto.Backend) time.Duration {
	if r.warmIdleTTL == nil {
		return defaultWarmIdleTTLMap()[backend]
	}
	ttl, ok := r.warmIdleTTL[backend]
	if !ok {
		return 0
	}
	return ttl
}

func (r *TeamCarrierRuntime) lookupSlotLocked(id string) *teamCarrierSlot {
	if r == nil {
		return nil
	}
	if s := r.slots[id]; s != nil {
		return s
	}
	if r.carrierSlots != nil {
		return r.carrierSlots[id]
	}
	return nil
}

func (r *TeamCarrierRuntime) retireSlotLocked(slot *teamCarrierSlot) (carrierID string, connID uint64, pid int) {
	if slot == nil {
		return "", 0, 0
	}
	if slot.idleTimer != nil {
		slot.idleTimer.Stop()
		slot.idleTimer = nil
	}
	slot.idle = false
	slot.stopping = true
	slot.finished = true
	delete(r.carrierSlots, slot.carrierInstanceID)
	return slot.carrierInstanceID, slot.connID, slot.pid
}

func (r *TeamCarrierRuntime) tryAcquireWarmSlot(req team.CarrierLaunchRequest, backend agentproto.Backend, sink roleDMRunSink) (int, bool) {
	if r == nil {
		return 0, false
	}
	key := warmSlotKey(req.ProjectID, req.RoleID, req.TaskID, req.TaskIsolated)
	tokenFilePath := strings.TrimSpace(req.TokenFilePath)
	reqSession := strings.TrimSpace(req.SessionID)
	wantPromptMode := ""
	if backend == agentproto.BackendAntigravity && r.app != nil {
		wantPromptMode = r.app.effectiveAntigravityPromptInjectionMode(r.app.effectiveHeadlessBaseEnv())
	}
	wantFingerprint := teamProfileFingerprint(r.app, backend, req.ModelProfile)
	wantBinaryFingerprint := ""
	if r.app != nil {
		wantBinaryFingerprint = r.app.currentBackendExpectedFingerprint(backend)
	}

	r.mu.Lock()
	if r.idleSlots == nil {
		r.mu.Unlock()
		return 0, false
	}
	slot := r.idleSlots[key]
	if slot == nil {
		r.mu.Unlock()
		return 0, false
	}
	delete(r.idleSlots, key)
	if slot.idleTimer != nil {
		slot.idleTimer.Stop()
		slot.idleTimer = nil
	}

	matched := !req.IsFreshSession &&
		req.RecycleReason == "" &&
		(slot.tokenFilePath != "" || (req.IsDirectChat && slot.isDirectChat)) &&
		slot.tokenFilePath == tokenFilePath &&
		slot.isDirectChat == req.IsDirectChat &&
		slot.roleHomeDir == strings.TrimSpace(req.RoleHomeDir) &&
		slot.backend == backend &&
		state.NormalizeBackendProfileID(backend, slot.modelProfile) == state.NormalizeBackendProfileID(backend, req.ModelProfile) &&
		slot.profileFingerprint == wantFingerprint &&
		(wantBinaryFingerprint == "" || slot.binaryFingerprint == "" || slot.binaryFingerprint == wantBinaryFingerprint) &&
		sameWorktreeDir(slot.worktreePath, slot.worktreeInfo, req.WorktreePath) &&
		slot.standingPrompt == req.StandingPrompt &&
		(backend != agentproto.BackendAntigravity || slot.promptInjectionMode == wantPromptMode) &&
		(reqSession == "" || slot.sessionID == reqSession) &&
		slot.connID != 0 &&
		!slot.stopping &&
		(!slot.relayBacked || r.app == nil || r.app.hasCarrierConnection(slot.carrierInstanceID, slot.connID))

	if matched {
		slot.idle = false
		slot.finished = false
		slot.awaitingPrompt = true
		slot.promptCommandID = ""
		slot.runID = req.RunID
		slot.instanceID = req.InstanceID
		slot.dmSink = sink
		slot.turnID = ""
		slot.assistantBuf.Reset()
		slot.runUsageBaseline = slot.lastSessionTotal
		r.slots[req.InstanceID] = slot
		if r.carrierSlots == nil {
			r.carrierSlots = map[string]*teamCarrierSlot{}
		}
		r.carrierSlots[slot.carrierInstanceID] = slot
		pid := slot.pid
		carrierID := slot.carrierInstanceID
		r.mu.Unlock()
		if r.app != nil {
			r.app.recordLocalRunLog(req.RunID, carrierID)
		}
		return pid, true
	}

	carrierID, connID, pid := r.retireSlotLocked(slot)
	r.mu.Unlock()

	go r.cleanupFinishedCarrier(carrierID, connID, pid)
	return 0, false
}

func statOptionalDir(path string) os.FileInfo {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil
	}
	info, err := os.Stat(trimmed)
	if err != nil || !info.IsDir() {
		return nil
	}
	return info
}

func sameWorktreeDir(slotPath string, slotInfo os.FileInfo, reqPath string) bool {
	if slotPath != reqPath {
		return false
	}
	if strings.TrimSpace(reqPath) == "" || slotInfo == nil {
		return true
	}
	curInfo, err := os.Stat(reqPath)
	if err != nil || !curInfo.IsDir() {
		return false
	}
	return os.SameFile(slotInfo, curInfo)
}

func (r *TeamCarrierRuntime) parkSlotLocked(slot *teamCarrierSlot, ttl time.Duration) *teamCarrierSlot {
	if slot == nil {
		return nil
	}
	if r.idleSlots == nil {
		r.idleSlots = map[string]*teamCarrierSlot{}
	}
	if r.carrierSlots == nil {
		r.carrierSlots = map[string]*teamCarrierSlot{}
	}
	key := warmSlotKey(slot.projectID, slot.roleID, slot.taskID, slot.taskIsolated)
	prev := r.idleSlots[key]
	if prev != nil && prev != slot {
		r.retireSlotLocked(prev)
	} else {
		prev = nil
	}
	slot.idle = true
	slot.finished = true
	slot.awaitingPrompt = true
	slot.promptCommandID = ""
	slot.runID = ""
	slot.turnID = ""
	slot.assistantBuf.Reset()
	r.carrierSlots[slot.carrierInstanceID] = slot
	r.idleSlots[key] = slot
	if slot.idleTimer != nil {
		slot.idleTimer.Stop()
	}
	slot.idleTimer = time.AfterFunc(ttl, func() {
		r.evictIdleSlot(key, slot)
	})
	return prev
}

func (r *TeamCarrierRuntime) evictIdleSlot(key string, target *teamCarrierSlot) {
	if r == nil || target == nil {
		return
	}
	r.mu.Lock()
	cur := r.idleSlots[key]
	if cur != target || !target.idle {
		r.mu.Unlock()
		return
	}
	delete(r.idleSlots, key)
	carrierID, connID, pid := r.retireSlotLocked(target)
	r.mu.Unlock()

	r.cleanupFinishedCarrier(carrierID, connID, pid)
}

func (r *TeamCarrierRuntime) ReleaseWarmRole(projectID, roleID string) {
	if r == nil {
		return
	}
	prefix := warmRoleKey(projectID, roleID)
	type retired struct {
		carrierID string
		connID    uint64
		pid       int
	}
	var targets []retired
	r.mu.Lock()
	for key, slot := range r.idleSlots {
		if key != prefix && !strings.HasPrefix(key, prefix+"::") {
			continue
		}
		delete(r.idleSlots, key)
		if slot == nil {
			continue
		}
		carrierID, connID, pid := r.retireSlotLocked(slot)
		targets = append(targets, retired{carrierID: carrierID, connID: connID, pid: pid})
	}
	r.mu.Unlock()

	for _, t := range targets {
		r.cleanupFinishedCarrier(t.carrierID, t.connID, t.pid)
	}
}

func (r *TeamCarrierRuntime) ReleaseWarmTask(projectID, roleID, taskID string) {
	if r == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	key := warmSlotKey(projectID, roleID, taskID, true)
	r.mu.Lock()
	slot := r.idleSlots[key]
	if slot == nil {
		r.mu.Unlock()
		return
	}
	delete(r.idleSlots, key)
	carrierID, connID, pid := r.retireSlotLocked(slot)
	r.mu.Unlock()
	r.cleanupFinishedCarrier(carrierID, connID, pid)
}

func (r *TeamCarrierRuntime) ReleaseAllWarm() {
	if r == nil {
		return
	}
	type target struct {
		carrierID string
		connID    uint64
		pid       int
	}
	r.mu.Lock()
	var targets []target
	for key, slot := range r.idleSlots {
		delete(r.idleSlots, key)
		if slot == nil {
			continue
		}
		carrierID, connID, pid := r.retireSlotLocked(slot)
		targets = append(targets, target{
			carrierID: carrierID,
			connID:    connID,
			pid:       pid,
		})
	}
	r.mu.Unlock()

	for _, t := range targets {
		r.cleanupFinishedCarrier(t.carrierID, t.connID, t.pid)
	}
}

func normalizeItemKind(kind string) string {
	s := strings.ToLower(strings.TrimSpace(kind))
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, "-", "")
	return s
}

func isAssistantTextItemKind(kind string) bool {
	switch normalizeItemKind(kind) {
	case "", "agentmessage", "assistantmessage", "message":
		return true
	default:
		return false
	}
}

func isCommandItemKind(kind string) bool {
	switch normalizeItemKind(kind) {
	case "commandexecution", "command", "toolcall", "dynamictoolcall", "mcptoolcall", "bash", "tool", "exec":
		return true
	default:
		return false
	}
}

func isCompactionItemKind(kind string) bool {
	switch normalizeItemKind(kind) {
	case "contextcompaction", "compaction":
		return true
	default:
		return false
	}
}

func isTrackableToolItemKind(kind string) bool {
	if isCommandItemKind(kind) {
		return true
	}
	switch normalizeItemKind(kind) {
	case "filechange", "delegatedtask", "websearch":
		return true
	default:
		return false
	}
}

func (r *TeamCarrierRuntime) observeItemStarted(ctx context.Context, connID uint64, instanceID string, coord *team.Coordinator, ev agentproto.Event) {
	r.observeItemCommandIntent(ctx, connID, instanceID, coord, ev)
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	var runID string
	var dmSink roleDMRunSink
	compactingItem := isCompactionItemKind(ev.ItemKind)
	if slot != nil && !slot.finished && r.sameConnLocked(slot, connID) {
		runID = slot.runID
		dmSink = slot.dmSink
		if compactingItem {
			slot.compacting = true
		}
	}
	r.mu.Unlock()
	if compactingItem && coord != nil && runID != "" {
		coord.RecordRunCompacting(runID, true)
	}
	if phase := classifyTeamRunPhase(ev); phase != "" {
		if dmSink != nil {
			dmSink.OnPhase(phase)
		} else if coord != nil && runID != "" {
			coord.RecordRunPhase(runID, phase)
		}
	}
	if coord != nil && runID != "" {
		r.recordCompactActivity(coord, runID, ev)
		if ev.ItemID != "" || ev.ItemKind != "" {
			coord.RecordRunEvent(runID, ev.ItemID, ev.ItemKind, isTrackableToolItemKind(ev.ItemKind), false)
		}
		if isTrackableToolItemKind(ev.ItemKind) {
			coord.RecordLocalToolCall(runID)
		}
	}
}

func classifyTeamRunPhase(ev agentproto.Event) string {
	kind := strings.ToLower(strings.TrimSpace(ev.ItemKind))
	name := strings.ToLower(strings.TrimSpace(ev.Name))
	preview := strings.ToLower(strings.TrimSpace(ev.Preview))
	cmd := strings.ToLower(strings.TrimSpace(xutil.MetadataString(ev.Metadata, "command")))
	combined := name + " " + cmd + " " + preview

	switch {
	case strings.Contains(combined, "teamctl msg send") ||
		strings.Contains(combined, "teamctl task reply") ||
		strings.Contains(combined, "teamctl decision ask") ||
		strings.Contains(combined, "teamctl artifact publish"):
		return "发消息"
	case strings.Contains(kind, "subagent") || strings.Contains(name, "subagent"):
		return "子代理执行中"
	case strings.Contains(kind, "reasoning") || strings.Contains(kind, "thinking"):
		return "思考中"
	case kind == "command" || kind == "commandexecution" || strings.Contains(kind, "exec") || strings.Contains(kind, "shell") || strings.Contains(name, "command") || strings.Contains(name, "bash"):
		return "跑命令"
	case strings.Contains(kind, "file") || strings.Contains(name, "edit") || strings.Contains(name, "write") || strings.Contains(name, "patch"):
		return "改文件"
	case strings.Contains(name, "read") || strings.Contains(name, "grep") || strings.Contains(name, "glob") || strings.Contains(name, "search") || strings.Contains(name, "list") || strings.Contains(name, "view"):
		return "读代码"
	case strings.Contains(kind, "web") || strings.Contains(name, "web") || strings.Contains(name, "fetch"):
		return "联网搜索"
	case isTrackableToolItemKind(ev.ItemKind):
		return "执行工具"
	default:
		return ""
	}
}

func (r *TeamCarrierRuntime) observeItemCommandIntent(ctx context.Context, connID uint64, instanceID string, coord *team.Coordinator, ev agentproto.Event) {
	if coord == nil || !isCommandItemKind(ev.ItemKind) {
		return
	}
	snippet := strings.TrimSpace(ev.Preview + " " + ev.Delta + " " + ev.Name + " " + xutil.MetadataString(ev.Metadata, "command"))
	if snippet == "" {
		return
	}
	if _, ok := team.DetectSendIntentCommand(snippet); !ok {
		return
	}
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	var runID string
	if slot != nil && !slot.finished && r.sameConnLocked(slot, connID) {
		runID = slot.runID
	}
	r.mu.Unlock()
	if runID != "" {
		coord.NotifySendIntent(ctx, runID, snippet)
	}
}

func (r *TeamCarrierRuntime) observeItemDelta(connID uint64, instanceID string, ev agentproto.Event) {
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	var runID string
	var dmSink roleDMRunSink
	assistantDelta := ev.Delta != "" && isAssistantTextItemKind(ev.ItemKind)
	if slot != nil && !slot.finished && r.sameConnLocked(slot, connID) {
		runID = slot.runID
		dmSink = slot.dmSink
		if assistantDelta && dmSink == nil {
			rem := maxAssistantTextBufferBytes - slot.assistantBuf.Len()
			if rem > 0 {
				chunk := ev.Delta
				if len(chunk) > rem {
					chunk = chunk[:rem]
				}
				slot.assistantBuf.WriteString(chunk)
			}
		}
	}
	r.mu.Unlock()
	if dmSink != nil && assistantDelta {
		dmSink.OnAssistantDelta(ev.ItemID, ev.Delta)
	}
	if coord := r.getCoordinator(); coord != nil && runID != "" && (ev.Delta != "" || ev.Preview != "") {
		coord.RecordRunEvent(runID, ev.ItemID, ev.ItemKind, false, false)
	}
}

func (r *TeamCarrierRuntime) observeItemCompleted(connID uint64, instanceID string, coord *team.Coordinator, ev agentproto.Event) {
	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	var runID, projID, roleID, taskID string
	var taskIsolated bool
	compactingItem := isCompactionItemKind(ev.ItemKind)
	if slot != nil && !slot.finished && r.sameConnLocked(slot, connID) {
		runID = slot.runID
		projID = slot.projectID
		roleID = slot.roleID
		taskID = slot.taskID
		taskIsolated = slot.taskIsolated
		if compactingItem {
			slot.compacting = false
		}
	}
	r.mu.Unlock()
	if coord != nil && runID != "" {
		coord.RecordRunEvent(runID, ev.ItemID, ev.ItemKind, false, isTrackableToolItemKind(ev.ItemKind))
	}
	if compactingItem {
		if coord != nil {
			if runID != "" {
				coord.RecordRunCompacting(runID, false)
			}
			if coord.Ledger() != nil && projID != "" && roleID != "" {
				scopeTaskID := ""
				if taskIsolated {
					scopeTaskID = taskID
				}
				coord.Ledger().ResetSessionForScope(projID, roleID, scopeTaskID)
			}
		}
		return
	}
	if isTrackableToolItemKind(ev.ItemKind) {
		if coord != nil && runID != "" {
			coord.RecordLocalToolCall(runID)
		}
		return
	}
	if !isAssistantTextItemKind(ev.ItemKind) {
		return
	}
	r.mu.Lock()
	slot = r.lookupSlotLocked(instanceID)
	var text string
	var dmSink roleDMRunSink
	if slot != nil && !slot.finished && r.sameConnLocked(slot, connID) {
		runID = slot.runID
		dmSink = slot.dmSink
		text = strings.TrimSpace(ev.Preview)
		if text == "" {
			text = strings.TrimSpace(ev.Delta)
		}
		if text == "" {
			text = strings.TrimSpace(slot.assistantBuf.String())
		}
		slot.assistantBuf.Reset()
	}
	r.mu.Unlock()
	if dmSink != nil && (ev.ItemID != "" || text != "") {
		dmSink.OnAssistantItemCompleted(ev.ItemID, text)
	} else {
		recordGroupAssistantCompletion(coord, runID, text)
	}
}

// Both local protocol items and remote normalized finals retain assistant text
// for the coordinator's bounded anti-silence fallback.
func recordGroupAssistantCompletion(coord *team.Coordinator, runID, text string) {
	if coord != nil && strings.TrimSpace(runID) != "" && strings.TrimSpace(text) != "" {
		coord.RecordAssistantText(runID, text)
	}
}

func nonNegativeDelta(cur, base int) int {
	if cur <= base {
		return 0
	}
	return cur - base
}

func (r *TeamCarrierRuntime) observeTokenUsage(connID uint64, instanceID string, coord *team.Coordinator, ev agentproto.Event) {
	if ev.TokenUsage == nil || coord == nil {
		return
	}
	contextUsed := ev.TokenUsage.Last.TotalTokens
	if contextUsed <= 0 {
		contextUsed = ev.TokenUsage.Last.InputTokens + ev.TokenUsage.Last.OutputTokens
	}
	contextWindow := 0
	if ev.TokenUsage.ModelContextWindow != nil && *ev.TokenUsage.ModelContextWindow > 0 {
		contextWindow = *ev.TokenUsage.ModelContextWindow
	}
	tot := ev.TokenUsage.Total

	r.mu.Lock()
	slot := r.lookupSlotLocked(instanceID)
	var projID, roleID, taskID, runID string
	var taskIsolated bool
	var runUsage team.RunTokenUsage
	if slot != nil && r.sameConnLocked(slot, connID) {
		projID, roleID, taskID, runID = slot.projectID, slot.roleID, slot.taskID, slot.runID
		taskIsolated = slot.taskIsolated
		if tot.InputTokens < slot.lastSessionTotal.InputTokens ||
			tot.OutputTokens < slot.lastSessionTotal.OutputTokens ||
			tot.TotalTokens < slot.lastSessionTotal.TotalTokens {
			slot.runUsageBaseline = agentproto.TokenUsageBreakdown{}
		}
		if tot.InputTokens > 0 || tot.CachedInputTokens > 0 || tot.OutputTokens > 0 || tot.ReasoningOutputTokens > 0 || tot.TotalTokens > 0 {
			slot.lastSessionTotal = tot
		}
		runUsage = team.RunTokenUsage{
			InputTokens:           nonNegativeDelta(tot.InputTokens, slot.runUsageBaseline.InputTokens),
			CachedInputTokens:     nonNegativeDelta(tot.CachedInputTokens, slot.runUsageBaseline.CachedInputTokens),
			OutputTokens:          nonNegativeDelta(tot.OutputTokens, slot.runUsageBaseline.OutputTokens),
			ReasoningOutputTokens: nonNegativeDelta(tot.ReasoningOutputTokens, slot.runUsageBaseline.ReasoningOutputTokens),
			ContextTokens:         contextUsed,
			ContextWindow:         contextWindow,
		}
	}
	r.mu.Unlock()
	if projID != "" && roleID != "" && contextWindow > 0 && contextUsed > 0 {
		pct := (contextUsed * 100) / contextWindow
		if taskIsolated && strings.TrimSpace(taskID) != "" {
			coord.RecordContextUsageForScope(projID, roleID, taskID, contextUsed, pct)
		} else {
			coord.RecordContextUsage(projID, roleID, contextUsed, pct)
		}
	}
	if runID != "" {
		coord.RecordRunTokenUsage(context.Background(), runID, runUsage)
	}
}

func (r *TeamCarrierRuntime) SteerActiveTurn(ctx context.Context, projectID, roleID, prompt string) (bool, error) {
	return r.SteerActiveTurnForTask(ctx, projectID, roleID, "", prompt)
}

func (r *TeamCarrierRuntime) SteerActiveTurnForTask(_ context.Context, projectID, roleID, taskID, prompt string) (bool, error) {
	if r == nil || r.app == nil || strings.TrimSpace(prompt) == "" {
		return false, nil
	}
	taskID = strings.TrimSpace(taskID)
	r.mu.Lock()
	var targetWSID, sessionID, turnID string
	var compacting bool
	var matchedCount int
	for _, slot := range r.slots {
		if slot == nil || slot.finished || slot.stopping || slot.idle {
			continue
		}
		if slot.projectID != projectID || slot.roleID != roleID {
			continue
		}
		if taskID != "" && strings.TrimSpace(slot.taskID) != taskID {
			continue
		}
		if !team.SupportsLiveTurnSteer(slot.backend) {
			continue
		}
		if strings.TrimSpace(slot.sessionID) == "" || strings.TrimSpace(slot.turnID) == "" || slot.connID == 0 {
			continue
		}
		matchedCount++
		if matchedCount > 1 {
			break
		}
		targetWSID = slot.carrierInstanceID
		if targetWSID == "" {
			targetWSID = slot.instanceID
		}
		sessionID = slot.sessionID
		turnID = slot.turnID
		compacting = slot.compacting
	}
	r.mu.Unlock()
	if matchedCount != 1 {
		return false, nil
	}
	if compacting {
		return false, team.ErrCarrierCompacting
	}
	cmd := agentproto.Command{
		CommandID: team.NewID("tsteer"),
		IssuedAt:  time.Now().UTC(),
		Kind:      agentproto.CommandTurnSteer,
		Origin: agentproto.Origin{
			Surface: "team:" + strings.TrimSpace(projectID),
			UserID:  roleID,
			ChatID:  projectID,
		},
		Target: agentproto.Target{
			ThreadID: strings.TrimSpace(sessionID),
			TurnID:   strings.TrimSpace(turnID),
		},
		Prompt: agentproto.Prompt{
			Inputs: []agentproto.Input{{
				Type: agentproto.InputText,
				Text: prompt,
			}},
		},
	}
	if err := r.app.SendCarrierCommand(targetWSID, cmd); err != nil {
		return false, err
	}
	return true, nil
}
