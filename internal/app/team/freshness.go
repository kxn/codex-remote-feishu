package team

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

type FreshnessResult struct {
	Held              bool          `json:"held,omitempty"`
	DraftID           string        `json:"draftId,omitempty"`
	Target            string        `json:"target,omitempty"`
	UnseenCount       int           `json:"unseenCount,omitempty"`
	ReviewerIsolation bool          `json:"reviewerIsolation,omitempty"`
	Hint              string        `json:"hint,omitempty"`
	UnseenMessages    []TeamMessage `json:"unseenMessages,omitempty"`
	UnseenEnvelopes   []string      `json:"unseenEnvelopes,omitempty"`
}

type HeldWriteDraft struct {
	ID          string
	RunID       string
	ProjectID   string
	RoleID      string
	Kind        string
	Target      string
	PayloadJSON string
	HeldMaxSeq  int64
	CreatedAt   time.Time
}

// VisibleDeliveryLedger tracks the highest message seq each role has actually
// seen in its active live session (via wake input, explicit read, own send, or hold),
// separated from persistent read cursors and reset on fresh/recycled/compacted sessions.
type VisibleDeliveryLedger struct {
	mu           sync.Mutex
	seen         map[string]map[string]int64
	sessionFresh map[string]bool
	drafts       map[string]HeldWriteDraft
	now          func() time.Time
}

func NewVisibleDeliveryLedger(nowFn func() time.Time) *VisibleDeliveryLedger {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &VisibleDeliveryLedger{
		seen:         map[string]map[string]int64{},
		sessionFresh: map[string]bool{},
		drafts:       map[string]HeldWriteDraft{},
		now:          nowFn,
	}
}

func ledgerRoleKey(projectID, roleID string) string {
	return strings.TrimSpace(projectID) + "|" + strings.TrimSpace(roleID)
}

func ledgerScopeKey(projectID, roleID, taskID string) string {
	base := ledgerRoleKey(projectID, roleID)
	if tid := strings.TrimSpace(taskID); tid != "" {
		return base + "|" + tid
	}
	return base
}

func callerLedgerScopeTaskID(caller callerContext) string {
	if caller.Role.EffectiveMaxConcurrency() > 1 && strings.TrimSpace(caller.Auth.TaskID) != "" {
		return strings.TrimSpace(caller.Auth.TaskID)
	}
	return ""
}

func (l *VisibleDeliveryLedger) GetSeen(projectID, roleID, target string) int64 {
	return l.GetSeenForScope(projectID, roleID, "", target)
}

func (l *VisibleDeliveryLedger) GetSeenForScope(projectID, roleID, taskID, target string) int64 {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	targets := l.seen[ledgerScopeKey(projectID, roleID, taskID)]
	if targets == nil {
		return 0
	}
	return targets[strings.TrimSpace(target)]
}

func (l *VisibleDeliveryLedger) RecordSeen(projectID, roleID, target string, maxSeq int64) {
	l.RecordSeenForScope(projectID, roleID, "", target, maxSeq)
}

func (l *VisibleDeliveryLedger) RecordSeenForScope(projectID, roleID, taskID, target string, maxSeq int64) {
	if l == nil || maxSeq <= 0 {
		return
	}
	roleKey := ledgerScopeKey(projectID, roleID, taskID)
	target = strings.TrimSpace(target)
	if roleKey == "|" || target == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	targets := l.seen[roleKey]
	if targets == nil {
		targets = map[string]int64{}
		l.seen[roleKey] = targets
	}
	if maxSeq > targets[target] {
		targets[target] = maxSeq
	}
}

func (l *VisibleDeliveryLedger) ResetSession(projectID, roleID string) {
	l.ResetSessionForScope(projectID, roleID, "")
}

func (l *VisibleDeliveryLedger) ResetSessionForScope(projectID, roleID, taskID string) {
	if l == nil {
		return
	}
	roleKey := ledgerScopeKey(projectID, roleID, taskID)
	l.mu.Lock()
	delete(l.seen, roleKey)
	if l.sessionFresh == nil {
		l.sessionFresh = map[string]bool{}
	}
	l.sessionFresh[roleKey] = true
	l.mu.Unlock()
}

func (l *VisibleDeliveryLedger) IsSessionFresh(projectID, roleID string) bool {
	return l.IsSessionFreshForScope(projectID, roleID, "")
}

func (l *VisibleDeliveryLedger) IsSessionFreshForScope(projectID, roleID, taskID string) bool {
	if l == nil {
		return false
	}
	roleKey := ledgerScopeKey(projectID, roleID, taskID)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sessionFresh[roleKey]
}

func (l *VisibleDeliveryLedger) SaveDraft(draft HeldWriteDraft) HeldWriteDraft {
	if l == nil {
		return draft
	}
	if draft.ID == "" {
		draft.ID = NewID("draft")
	}
	draft.CreatedAt = l.now().UTC()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.drafts) > 256 {
		cutoff := draft.CreatedAt.Add(-30 * time.Minute)
		for id, d := range l.drafts {
			if d.CreatedAt.Before(cutoff) {
				delete(l.drafts, id)
			}
		}
	}
	l.drafts[draft.ID] = draft
	return draft
}

func (l *VisibleDeliveryLedger) PopDraft(draftID, projectID, roleID string) (HeldWriteDraft, bool) {
	d, ok, _ := l.PopDraftOfKind(draftID, projectID, roleID, "")
	return d, ok
}

func (l *VisibleDeliveryLedger) PopDraftOfKind(draftID, projectID, roleID, expectedKind string) (HeldWriteDraft, bool, bool) {
	if l == nil {
		return HeldWriteDraft{}, false, false
	}
	draftID = strings.TrimSpace(draftID)
	if draftID == "" {
		return HeldWriteDraft{}, false, false
	}
	expectedKind = strings.TrimSpace(expectedKind)
	l.mu.Lock()
	defer l.mu.Unlock()
	d, ok := l.drafts[draftID]
	if !ok {
		return HeldWriteDraft{}, false, false
	}
	if d.ProjectID != projectID || d.RoleID != roleID {
		return HeldWriteDraft{}, false, false
	}
	if expectedKind != "" && strings.TrimSpace(d.Kind) != expectedKind {
		return HeldWriteDraft{}, false, true
	}
	delete(l.drafts, draftID)
	return d, true, false
}

func listUnseenForRole(ctx context.Context, store *Store, ledger *VisibleDeliveryLedger, projectID, roleID, target string, chatOnly bool, minBaselineSeq int64) ([]TeamMessage, int64, error) {
	return listUnseenForRoleInScope(ctx, store, ledger, projectID, roleID, "", target, chatOnly, minBaselineSeq)
}

func listUnseenForRoleInScope(ctx context.Context, store *Store, ledger *VisibleDeliveryLedger, projectID, roleID, scopeTaskID, target string, chatOnly bool, minBaselineSeq int64) ([]TeamMessage, int64, error) {
	if store == nil || strings.TrimSpace(target) == "" {
		return nil, 0, nil
	}
	var baseline int64
	if ledger != nil && ledger.IsSessionFreshForScope(projectID, roleID, scopeTaskID) {
		baseline = ledger.GetSeenForScope(projectID, roleID, scopeTaskID, target)
	} else {
		cursor, err := store.GetReadCursor(ctx, projectID, roleID, target)
		if err != nil {
			return nil, 0, err
		}
		baseline = cursor.LastReadSeq
		if seen := ledger.GetSeenForScope(projectID, roleID, scopeTaskID, target); seen > baseline {
			baseline = seen
		}
	}
	if minBaselineSeq > baseline {
		baseline = minBaselineSeq
	}
	limit := 100
	if baseline == 0 {
		limit = 20
	}
	msgs, err := store.ListMessages(ctx, ListMessagesQuery{
		ProjectID: projectID,
		Target:    target,
		AfterSeq:  baseline,
		Limit:     limit,
		Latest:    baseline == 0,
		ChatOnly:  chatOnly,
	})
	if err != nil {
		return nil, baseline, err
	}
	var unseen []TeamMessage
	maxSeq := baseline
	for _, m := range msgs {
		if m.Seq > maxSeq {
			maxSeq = m.Seq
		}
		if m.SenderID == roleID && (m.SenderType == "agent" || m.SenderType == "system") {
			continue
		}
		unseen = append(unseen, m)
	}
	return unseen, maxSeq, nil
}

func checkWriteHold(
	ctx context.Context,
	store *Store,
	ledger *VisibleDeliveryLedger,
	caller callerContext,
	kind, target string,
	chatOnly bool,
	payloadJSON string,
	minBaselineSeq int64,
) (*FreshnessResult, error) {
	scopeTaskID := callerLedgerScopeTaskID(caller)
	unseen, maxSeq, err := listUnseenForRoleInScope(ctx, store, ledger, caller.Project.ID, caller.Role.ID, scopeTaskID, target, chatOnly, minBaselineSeq)
	if err != nil || len(unseen) == 0 {
		return nil, err
	}
	draft := ledger.SaveDraft(HeldWriteDraft{
		RunID:       caller.Auth.RunID,
		ProjectID:   caller.Project.ID,
		RoleID:      caller.Role.ID,
		Kind:        kind,
		Target:      target,
		PayloadJSON: payloadJSON,
		HeldMaxSeq:  maxSeq,
	})
	res := &FreshnessResult{
		Held:              true,
		DraftID:           draft.ID,
		Target:            target,
		UnseenCount:       len(unseen),
		ReviewerIsolation: caller.Role.ReviewerIsolation,
	}
	if caller.Role.ReviewerIsolation {
		res.Hint = "目标话题有未读新消息，因开启独立验收隔离视角已隐藏正文；如确认继续发送请附带 --send-draft " + draft.ID + " 或先 --discard-draft。"
		ledger.RecordSeenForScope(caller.Project.ID, caller.Role.ID, scopeTaskID, target, maxSeq)
		_ = store.AdvanceReadCursor(ctx, caller.Project.ID, caller.Role.ID, target, maxSeq, unseen[len(unseen)-1].ShortID)
		return res, nil
	}
	res.Hint = "写入前检测到目标话题有新消息，草稿已暂存。请先阅读未读消息，若内容仍适用执行原命令加 --send-draft " + draft.ID + "，否则加 --discard-draft " + draft.ID + " 后重新撰写。"
	res.UnseenMessages = unseen
	for _, m := range unseen {
		res.UnseenEnvelopes = append(res.UnseenEnvelopes, FormatMessageEnvelope(m))
	}
	ledger.RecordSeenForScope(caller.Project.ID, caller.Role.ID, scopeTaskID, target, maxSeq)
	_ = store.AdvanceReadCursor(ctx, caller.Project.ID, caller.Role.ID, target, maxSeq, unseen[len(unseen)-1].ShortID)
	return res, nil
}

func collectAttachUnseen(
	ctx context.Context,
	store *Store,
	ledger *VisibleDeliveryLedger,
	caller callerContext,
	target string,
	chatOnly bool,
) *FreshnessResult {
	scopeTaskID := callerLedgerScopeTaskID(caller)
	unseen, maxSeq, err := listUnseenForRoleInScope(ctx, store, ledger, caller.Project.ID, caller.Role.ID, scopeTaskID, target, chatOnly, 0)
	if err != nil || len(unseen) == 0 {
		return nil
	}
	res := &FreshnessResult{
		Target:            target,
		UnseenCount:       len(unseen),
		ReviewerIsolation: caller.Role.ReviewerIsolation,
	}
	if caller.Role.ReviewerIsolation {
		res.Hint = "目标话题有未读讨论（独立验收视角已省略正文）。"
		ledger.RecordSeenForScope(caller.Project.ID, caller.Role.ID, scopeTaskID, target, maxSeq)
		_ = store.AdvanceReadCursor(ctx, caller.Project.ID, caller.Role.ID, target, maxSeq, unseen[len(unseen)-1].ShortID)
		return res
	}
	res.UnseenMessages = unseen
	for _, m := range unseen {
		res.UnseenEnvelopes = append(res.UnseenEnvelopes, FormatMessageEnvelope(m))
	}
	ledger.RecordSeenForScope(caller.Project.ID, caller.Role.ID, scopeTaskID, target, maxSeq)
	_ = store.AdvanceReadCursor(ctx, caller.Project.ID, caller.Role.ID, target, maxSeq, unseen[len(unseen)-1].ShortID)
	return res
}

func resolveDraftRequest[T any](
	w http.ResponseWriter,
	ledger *VisibleDeliveryLedger,
	caller callerContext,
	expectedKind string,
	sendDraft string,
	discardDraft string,
	applySaved func(draftID string, saved T),
) (minBaseline int64, handled bool) {
	if discardID := strings.TrimSpace(discardDraft); discardID != "" {
		_, popped := ledger.PopDraft(discardID, caller.Project.ID, caller.Role.ID)
		writeJSONOK(w, map[string]any{"ok": true, "discarded": popped, "draftId": discardID})
		return 0, true
	}
	draftID := strings.TrimSpace(sendDraft)
	if draftID == "" {
		return 0, false
	}
	draft, ok, kindMismatch := ledger.PopDraftOfKind(draftID, caller.Project.ID, caller.Role.ID, expectedKind)
	if kindMismatch {
		writeJSONError(w, http.StatusBadRequest, "draft_kind_mismatch", "held draft belongs to a different command kind")
		return 0, true
	}
	if !ok {
		writeJSONError(w, http.StatusNotFound, "draft_not_found", "held draft not found or already consumed")
		return 0, true
	}
	var saved T
	if err := json.Unmarshal([]byte(draft.PayloadJSON), &saved); err == nil && applySaved != nil {
		applySaved(draftID, saved)
	}
	return draft.HeldMaxSeq, false
}

func enforceWriteHold(
	ctx context.Context,
	w http.ResponseWriter,
	coord *Coordinator,
	caller callerContext,
	kind string,
	target string,
	chatOnly bool,
	req any,
	minBaseline int64,
) bool {
	draftJSON, _ := json.Marshal(req)
	holdRes, holdErr := checkWriteHold(ctx, coord.store, coord.ledger, caller, kind, target, chatOnly, string(draftJSON), minBaseline)
	if holdErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "freshness_check_failed", holdErr.Error())
		return true
	}
	if holdRes != nil {
		writeJSONStatus(w, http.StatusConflict, holdRes)
		return true
	}
	return false
}
