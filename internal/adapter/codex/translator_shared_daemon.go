package codex

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/jsonrpcutil"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

// NewSharedDaemonTranslator constructs a Codex translator configured to share
// an external Codex app-server daemon alongside desktop/IDE/CLI clients.
func NewSharedDaemonTranslator(instanceID string) *Translator {
	t := NewTranslator(instanceID)
	t.sharedDaemon = true
	t.subagentRootByThread = make(map[string]string)
	return t
}

// Only a spawn establishes ancestry. An "interacted" item can point back
// from the child to its parent, and a child can run several turns per root.
func (t *Translator) observeSubagentSpawn(message map[string]any) {
	item := lookupMap(message, "params", "item")
	if item["type"] != "subAgentActivity" || item["kind"] != "started" {
		return
	}
	child := lookupString(item, "agentThreadId")
	parent := lookupString(message, "params", "threadId")
	turn := lookupString(message, "params", "turnId")
	if child == "" || parent == "" || child == parent || turn == "" || t.activeTurnByThread[parent] != turn {
		return
	}
	root := turn
	if t.internalTurnIDs[turn] && t.subagentRootByThread[parent] != "" {
		root = t.subagentRootByThread[parent]
	}
	t.subagentRootByThread[child] = root
}

func (t *Translator) markSubagentTurn(threadID, turnID, rootID string) {
	if rootID == "" || turnID == "" || turnID == rootID || t.subagentRootByThread[threadID] != rootID {
		return
	}
	t.internalTurnIDs[turnID] = true
	t.turnInitiators[turnID] = agentproto.Initiator{Kind: agentproto.InitiatorInternalHelper}
}

func (t *Translator) translateThreadSubscribe(command agentproto.Command) ([][]byte, error) {
	threadID := strings.TrimSpace(command.Target.ThreadID)
	if threadID == "" {
		return nil, nil
	}
	if cwd := pathcanon.Native(command.Target.CWD); cwd != "" {
		t.knownThreadCWD[threadID] = cwd
	}
	if t.subscribedThreads[threadID] {
		t.currentThreadID = threadID
		return nil, nil
	}
	frame, err := t.buildSharedThreadSubscribeFrame(threadID)
	if err != nil {
		return nil, err
	}
	return [][]byte{frame}, nil
}

func (t *Translator) buildSharedThreadSubscribeFrame(threadID string) ([]byte, error) {
	requestID := t.NextRequest("thread-subscribe")
	t.pendingThreadSubscribe[requestID] = threadID
	payload := map[string]any{
		"id":     requestID,
		"method": "thread/resume",
		"params": map[string]any{
			"threadId":     threadID,
			"excludeTurns": true,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		delete(t.pendingThreadSubscribe, requestID)
		return nil, err
	}
	return append(raw, '\n'), nil
}

func (t *Translator) translateThreadUnsubscribe(command agentproto.Command) ([][]byte, error) {
	threadID := strings.TrimSpace(command.Target.ThreadID)
	if threadID == "" {
		return nil, nil
	}
	delete(t.pendingDeferredSubscribe, threadID)
	wasSubscribed := t.subscribedThreads[threadID]
	delete(t.subscribedThreads, threadID)
	if t.currentThreadID == threadID {
		t.currentThreadID = ""
	}
	if !wasSubscribed {
		return nil, nil
	}
	requestID := t.NextRequest("thread-unsubscribe")
	t.pendingSuppressedResponse[requestID] = suppressedResponseContext{
		Action:   "thread/unsubscribe",
		ThreadID: threadID,
	}
	payload := map[string]any{
		"id":     requestID,
		"method": "thread/unsubscribe",
		"params": map[string]any{
			"threadId": threadID,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return [][]byte{append(raw, '\n')}, nil
}

// SubscribedThreadIDs returns a deterministic list of threads currently subscribed
// by this shared-daemon translator so teardown can unsubscribe all of them.
func (t *Translator) SubscribedThreadIDs() []string {
	if t == nil || len(t.subscribedThreads) == 0 {
		return nil
	}
	ids := make([]string, 0, len(t.subscribedThreads))
	for tid, ok := range t.subscribedThreads {
		if ok && strings.TrimSpace(tid) != "" {
			ids = append(ids, tid)
		}
	}
	sort.Strings(ids)
	return ids
}

func (t *Translator) handleThreadSubscribeResponse(requestID, threadID string, message map[string]any) Result {
	if errMsg := jsonrpcutil.ExtractErrorMessage(message); errMsg != "" {
		lower := strings.ToLower(errMsg)
		if strings.Contains(lower, "no rollout found") {
			t.pendingDeferredSubscribe[threadID] = true
			t.Debugf("shared daemon subscribe deferred (0-turn thread): request=%s thread=%s", requestID, threadID)
			return Result{
				Suppress: true,
				Events: []agentproto.Event{{
					Kind:     agentproto.EventProtocolNotice,
					ThreadID: threadID,
					ProtocolNotice: &agentproto.ProtocolNotice{
						Method:   "thread/subscribe/deferred",
						Kind:     "codex_live_zero_turn_pending",
						Severity: "info",
						ThreadID: threadID,
						Summary:  "该会话在客户端刚创建、尚未发出首条消息，已进入待命同步；任一端发送首条消息后将自动连通。",
					},
				}},
			}
		}
		t.Debugf("shared daemon subscribe failed: request=%s thread=%s error=%s", requestID, threadID, errMsg)
		return Result{
			Suppress: true,
			Events: []agentproto.Event{agentproto.NewSystemErrorEvent(agentproto.ErrorInfo{
				Code:      "codex_live_subscribe_failed",
				Layer:     "server",
				Stage:     "thread_subscribe",
				Operation: string(agentproto.CommandThreadSubscribe),
				Message:   "连接共享 Codex 会话失败：" + errMsg,
				Details:   errMsg,
				ThreadID:  threadID,
				RequestID: requestID,
			})},
		}
	}
	delete(t.pendingDeferredSubscribe, threadID)
	t.subscribedThreads[threadID] = true
	t.currentThreadID = threadID
	cwd := pathcanon.Native(choose(lookupString(message, "result", "cwd"), t.knownThreadCWD[threadID]))
	if cwd != "" {
		t.knownThreadCWD[threadID] = cwd
	}
	events := t.recordThreadStartOrResumeObservedConfig(threadID, cwd, message)
	rec := parseThreadRecord(message["result"])
	if rec.RuntimeStatus != nil {
		events = append(events, agentproto.Event{
			Kind:          agentproto.EventThreadRuntimeStatusUpdated,
			ThreadID:      threadID,
			Status:        rec.RuntimeStatus.LegacyState(),
			Loaded:        rec.RuntimeStatus.IsLoaded(),
			TrafficClass:  agentproto.TrafficClassPrimary,
			Initiator:     agentproto.Initiator{Kind: agentproto.InitiatorRemoteSurface},
			RuntimeStatus: agentproto.CloneThreadRuntimeStatus(rec.RuntimeStatus),
		})
	}
	if settings := extractThreadSettingsFromResumeResponse(threadID, message); settings != nil {
		events = append(events, agentproto.Event{
			Kind:           agentproto.EventThreadSettingsUpdated,
			ThreadID:       threadID,
			ThreadSettings: settings,
		})
	}
	t.Debugf("shared daemon subscribed thread: request=%s thread=%s cwd=%s", requestID, threadID, cwd)
	return Result{
		Suppress: true,
		Events:   events,
	}
}

func extractThreadSettingsFromResumeResponse(threadID string, message map[string]any) *agentproto.ThreadSettingsUpdate {
	result := lookupMap(message, "result")
	if len(result) == 0 {
		return nil
	}
	return agentproto.NormalizeThreadSettingsUpdate(&agentproto.ThreadSettingsUpdate{
		ThreadID:        threadID,
		ModelProviderID: lookupString(message, "result", "modelProvider"),
		Model:           lookupString(message, "result", "model"),
		ReasoningEffort: lookupString(message, "result", "reasoningEffort"),
		ApprovalPolicy:  lookupString(message, "result", "approvalPolicy"),
		Sandbox:         xutil.FirstNonEmpty(lookupString(message, "result", "sandbox", "type"), lookupString(message, "result", "sandbox")),
	})
}

func (t *Translator) maybeDeferredSubscribeOutbound(threadID string, runtimeStatus *agentproto.ThreadRuntimeStatus) [][]byte {
	if !t.sharedDaemon || threadID == "" || !t.pendingDeferredSubscribe[threadID] {
		return nil
	}
	if runtimeStatus == nil || runtimeStatus.Type == agentproto.ThreadRuntimeStatusTypeNotLoaded {
		return nil
	}
	frame, err := t.buildSharedThreadSubscribeFrame(threadID)
	if err != nil {
		return nil
	}
	delete(t.pendingDeferredSubscribe, threadID)
	return [][]byte{frame}
}

func (t *Translator) handleSharedLoadedListResponse(requestID string, message map[string]any) (Result, bool) {
	if !t.pendingLoadedList[requestID] {
		return Result{}, false
	}
	delete(t.pendingLoadedList, requestID)
	rawData, _ := lookupAny(message, "result", "data").([]any)
	loaded := make(map[string]bool, len(rawData))
	for _, entry := range rawData {
		if tid := strings.TrimSpace(xutil.LookupStringFromAny(entry)); tid != "" {
			loaded[tid] = true
		}
	}
	if t.threadListRefresh != nil {
		t.threadListRefresh.loadedIDs = loaded
		t.threadListRefresh.loadedListKnown = true
		t.threadListRefresh.waitingForLoaded = false
		if !t.threadListRefreshWaitingForList() && len(t.threadListRefresh.pendingReads) == 0 {
			outbound := t.enqueueMissingLoadedReads()
			if len(outbound) != 0 {
				return Result{Suppress: true, OutboundToCodex: outbound}, true
			}
			return t.finishSharedThreadListRefresh(true), true
		}
		return Result{Suppress: true}, true
	}
	return Result{Suppress: true}, true
}

func (t *Translator) enqueueMissingLoadedReads() [][]byte {
	refresh := t.threadListRefresh
	if refresh == nil || !refresh.loadedListKnown || refresh.missingLoadedEnqueued {
		return nil
	}
	refresh.missingLoadedEnqueued = true
	if len(refresh.loadedIDs) == 0 {
		return nil
	}
	missingIDs := make([]string, 0, len(refresh.loadedIDs))
	for tid := range refresh.loadedIDs {
		if tid == "" || refresh.hiddenIDs[tid] {
			continue
		}
		if _, exists := refresh.records[tid]; exists {
			continue
		}
		missingIDs = append(missingIDs, tid)
	}
	if len(missingIDs) == 0 {
		return nil
	}
	sort.Strings(missingIDs)
	var outbound [][]byte
	for _, tid := range missingIDs {
		refresh.records[tid] = agentproto.ThreadSnapshotRecord{
			ThreadID: tid,
			Loaded:   true,
			State:    "idle",
			RuntimeStatus: &agentproto.ThreadRuntimeStatus{
				Type: agentproto.ThreadRuntimeStatusTypeIdle,
			},
		}
		refresh.order = append([]string{tid}, refresh.order...)
		readID := t.NextRequest("thread-read")
		refresh.pendingReads[readID] = tid
		payload := map[string]any{
			"id":     readID,
			"method": "thread/read",
			"params": map[string]any{"threadId": tid},
		}
		if raw, err := json.Marshal(payload); err == nil {
			outbound = append(outbound, append(raw, '\n'))
		}
	}
	return outbound
}

func (t *Translator) finishSharedThreadListRefresh(suppress bool) Result {
	if t.sharedDaemon && t.threadListRefresh != nil && t.threadListRefresh.loadedListKnown {
		for id, rec := range t.threadListRefresh.records {
			if t.threadListRefresh.loadedIDs[id] {
				rec.Loaded = true
				if rec.State == "" || rec.State == "notLoaded" {
					rec.State = "idle"
				}
				if rec.RuntimeStatus == nil || !rec.RuntimeStatus.IsLoaded() {
					rec.RuntimeStatus = &agentproto.ThreadRuntimeStatus{
						Type: agentproto.ThreadRuntimeStatusTypeIdle,
					}
				}
			} else {
				rec.Loaded = false
				rec.State = "notLoaded"
				rec.RuntimeStatus = &agentproto.ThreadRuntimeStatus{
					Type: agentproto.ThreadRuntimeStatusTypeNotLoaded,
				}
			}
			t.threadListRefresh.records[id] = rec
		}
	}
	return t.finishThreadListRefresh(suppress)
}

func extractRawThreadMap(result any) map[string]any {
	obj, ok := result.(map[string]any)
	if !ok || obj == nil {
		return nil
	}
	if thread, ok := obj["thread"].(map[string]any); ok && thread != nil {
		return thread
	}
	return obj
}

func extractRawThreadListObjects(result any) map[string]map[string]any {
	var raw []any
	switch value := result.(type) {
	case map[string]any:
		if current, ok := value["threads"].([]any); ok {
			raw = current
		}
		if len(raw) == 0 {
			if current, ok := value["data"].([]any); ok {
				raw = current
			}
		}
	case []any:
		raw = value
	}
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]map[string]any, len(raw))
	for _, entry := range raw {
		obj, ok := entry.(map[string]any)
		if !ok || obj == nil {
			continue
		}
		id := choose(
			xutil.LookupStringFromAny(obj["id"]),
			xutil.LookupStringFromAny(obj["threadId"]),
		)
		if id != "" {
			out[id] = obj
		}
	}
	return out
}

func isHiddenSharedDaemonThreadObject(raw map[string]any) bool {
	if len(raw) == 0 {
		return false
	}
	if strings.TrimSpace(xutil.LookupStringFromAny(raw["parentThreadId"])) != "" ||
		strings.TrimSpace(xutil.LookupStringFromAny(raw["parent_thread_id"])) != "" ||
		strings.TrimSpace(xutil.LookupStringFromAny(raw["agentRole"])) != "" ||
		strings.TrimSpace(xutil.LookupStringFromAny(raw["agent_role"])) != "" {
		return true
	}
	if isHiddenSharedDaemonSubagentSource(firstNonNil(raw["source"], raw["sessionSource"])) {
		return true
	}
	if xutil.LookupBoolFromAny(raw["ephemeral"]) {
		name := choose(xutil.LookupStringFromAny(raw["name"]), xutil.LookupStringFromAny(raw["title"]))
		preview := choose(xutil.LookupStringFromAny(raw["preview"]), xutil.LookupStringFromAny(raw["summary"]))
		if strings.TrimSpace(name) == "" && strings.TrimSpace(preview) == "" {
			return true
		}
	}
	return false
}

func isHiddenSharedDaemonSubagentSource(source any) bool {
	switch typed := source.(type) {
	case string:
		lower := strings.ToLower(strings.TrimSpace(typed))
		return strings.Contains(lower, "subagent") || lower == "exec" || lower == "mcp"
	case map[string]any:
		for key := range typed {
			if strings.EqualFold(strings.TrimSpace(key), "subagent") {
				return true
			}
		}
	}
	return false
}
