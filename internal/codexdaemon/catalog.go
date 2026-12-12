package codexdaemon

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/core/threadcatalogcontract"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	defaultCatalogTTL         = 2 * time.Second
	defaultCatalogCallTimeout = 4 * time.Second
)

// LiveCatalog queries the running shared Codex app-server daemon for both
// currently loaded (active in client UIs) and historical threads.
type LiveCatalog struct {
	ResolveBinary func() (string, []string)
	Fallback      threadcatalogcontract.PersistedThreadCatalog
	Logf          func(string, ...any)

	mu          sync.Mutex
	cachedAt    time.Time
	cachedList  []state.ThreadRecord
	cacheLimit  int
	nowOverride func() time.Time
}

// NewLiveCatalog builds a LiveCatalog backed by the shared Codex daemon with an
// optional read-only SQLite fallback when the daemon is temporarily unavailable.
func NewLiveCatalog(resolveBinary func() (string, []string), fallback threadcatalogcontract.PersistedThreadCatalog, logf func(string, ...any)) *LiveCatalog {
	return &LiveCatalog{
		ResolveBinary: resolveBinary,
		Fallback:      fallback,
		Logf:          logf,
	}
}

func (c *LiveCatalog) now() time.Time {
	if c != nil && c.nowOverride != nil {
		return c.nowOverride()
	}
	return time.Now().UTC()
}

func (c *LiveCatalog) RecentThreads(limit int) ([]state.ThreadRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	records, err := c.fetchRecentThreads(limit)
	if err != nil {
		if c.Fallback != nil {
			if c.Logf != nil {
				c.Logf("codex-live catalog fallback to persisted store: %v", err)
			}
			return c.Fallback.RecentThreads(limit)
		}
		return nil, err
	}
	if len(records) > limit {
		records = records[:limit]
	}
	return records, nil
}

func (c *LiveCatalog) RecentWorkspaces(limit int) (map[string]time.Time, error) {
	if limit <= 0 {
		limit = 50
	}
	fetchLimit := limit * 4
	if fetchLimit < 200 {
		fetchLimit = 200
	}
	records, err := c.fetchRecentThreads(fetchLimit)
	if err != nil {
		if c.Fallback != nil {
			if c.Logf != nil {
				c.Logf("codex-live workspace catalog fallback to persisted store: %v", err)
			}
			return c.Fallback.RecentWorkspaces(limit)
		}
		return nil, err
	}
	now := c.now()
	workspaces := make(map[string]time.Time, len(records))
	for _, rec := range records {
		key := pathcanon.Native(xutil.FirstNonEmpty(rec.WorkspaceKey, rec.CWD))
		if key == "" {
			continue
		}
		ts := rec.LastUsedAt
		if rec.Loaded {
			ts = now
		}
		if prev, ok := workspaces[key]; !ok || ts.After(prev) {
			workspaces[key] = ts
		}
	}
	return workspaces, nil
}

func (c *LiveCatalog) ThreadByID(threadID string) (*state.ThreadRecord, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultCatalogCallTimeout)
	defer cancel()

	conn, err := c.openInitializedConn(ctx)
	if err != nil {
		if c.Fallback != nil {
			return c.Fallback.ThreadByID(threadID)
		}
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	loadedSet := c.fetchLoadedSet(ctx, conn)
	rec, err := c.readThread(ctx, conn, threadID, loadedSet)
	if err != nil {
		if c.Fallback != nil {
			return c.Fallback.ThreadByID(threadID)
		}
		return nil, err
	}
	return rec, nil
}

func (c *LiveCatalog) ExplicitThreadNames(threadIDs []string) (map[string]string, error) {
	if len(threadIDs) == 0 {
		return map[string]string{}, nil
	}
	wanted := make(map[string]struct{}, len(threadIDs))
	for _, id := range threadIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			wanted[trimmed] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return map[string]string{}, nil
	}
	records, err := c.fetchRecentThreads(200)
	if err != nil {
		if nameCat, ok := c.Fallback.(threadcatalogcontract.ExplicitThreadNameCatalog); ok {
			return nameCat.ExplicitThreadNames(threadIDs)
		}
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(wanted))
	for _, rec := range records {
		if _, ok := wanted[rec.ThreadID]; !ok {
			continue
		}
		if name := strings.TrimSpace(rec.Name); name != "" {
			out[rec.ThreadID] = name
		}
	}
	return out, nil
}

func (c *LiveCatalog) openInitializedConn(ctx context.Context) (*Conn, error) {
	binary := "codex"
	var env []string
	if c != nil && c.ResolveBinary != nil {
		binary, env = c.ResolveBinary()
	}
	info, err := Probe(ctx, binary, env)
	if err != nil {
		return nil, err
	}
	conn, err := Dial(ctx, info, env)
	if err != nil {
		return nil, err
	}
	if err := conn.Initialize(ctx, "codex-remote-catalog", "dev"); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (c *LiveCatalog) fetchRecentThreads(limit int) ([]state.ThreadRecord, error) {
	now := c.now()
	c.mu.Lock()
	if len(c.cachedList) > 0 && now.Sub(c.cachedAt) < defaultCatalogTTL && c.cacheLimit >= limit {
		cloned := append([]state.ThreadRecord(nil), c.cachedList...)
		c.mu.Unlock()
		return cloned, nil
	}
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), defaultCatalogCallTimeout)
	defer cancel()

	conn, err := c.openInitializedConn(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	loadedSet := c.fetchLoadedSet(ctx, conn)

	fetchLimit := limit
	if fetchLimit < 100 {
		fetchLimit = 100
	}
	byID := make(map[string]state.ThreadRecord, fetchLimit+len(loadedSet))
	hiddenIDs := make(map[string]bool)
	cursor := ""
	const maxPages = 3
	for page := 0; page < maxPages; page++ {
		params := map[string]any{
			"limit":          100,
			"sortKey":        "updated_at",
			"modelProviders": []any{},
			"archived":       false,
			"sourceKinds":    []any{},
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		rawList, err := conn.Call(ctx, "thread/list", params)
		if err != nil {
			return nil, err
		}
		var listResp struct {
			Data       []daemonThreadPayload `json:"data"`
			NextCursor string                `json:"nextCursor"`
		}
		if err := json.Unmarshal(rawList, &listResp); err != nil {
			return nil, err
		}
		for _, item := range listResp.Data {
			id := strings.TrimSpace(item.ID)
			if isHiddenLiveThread(item) {
				if id != "" {
					hiddenIDs[id] = true
				}
				continue
			}
			rec := item.toThreadRecord(loadedSet)
			if rec.ThreadID == "" {
				continue
			}
			byID[rec.ThreadID] = rec
		}
		next := strings.TrimSpace(listResp.NextCursor)
		if next == "" || len(byID) >= fetchLimit {
			break
		}
		cursor = next
	}

	// Ensure every currently loaded non-hidden thread (including freshly created
	// 0-turn threads that have not materialized a rollout file yet) appears in the catalog.
	for loadedID := range loadedSet {
		if hiddenIDs[loadedID] {
			continue
		}
		if _, exists := byID[loadedID]; exists {
			continue
		}
		rec, readErr := c.readThread(ctx, conn, loadedID, loadedSet)
		if readErr == nil {
			if rec == nil || rec.ThreadID == "" {
				hiddenIDs[loadedID] = true
			} else {
				byID[rec.ThreadID] = *rec
			}
		}
	}

	if c.Fallback != nil {
		if fbRecords, fbErr := c.Fallback.RecentThreads(fetchLimit); fbErr == nil {
			for _, fb := range fbRecords {
				id := strings.TrimSpace(fb.ThreadID)
				if id == "" || hiddenIDs[id] {
					continue
				}
				if existing, ok := byID[id]; ok {
					byID[id] = mergeLiveThreadWithFallback(existing, fb)
					continue
				}
				if loadedSet[id] {
					fb.Loaded = true
					if strings.TrimSpace(fb.State) == "" || fb.State == "notLoaded" {
						fb.State = "idle"
					}
					if fb.RuntimeStatus == nil {
						fb.RuntimeStatus = &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeIdle}
					}
				} else {
					fb.Loaded = false
					if strings.TrimSpace(fb.State) == "" {
						fb.State = "notLoaded"
					}
				}
				byID[id] = fb
			}
		}
		for id, rec := range byID {
			if strings.TrimSpace(rec.Name) == "" && strings.TrimSpace(rec.PersistedName) == "" &&
				strings.TrimSpace(rec.Preview) == "" && strings.TrimSpace(rec.FirstUserMessage) == "" {
				if fbRec, err := c.Fallback.ThreadByID(id); err == nil && fbRec != nil {
					byID[id] = mergeLiveThreadWithFallback(rec, *fbRec)
				}
			}
		}
	}

	out := make([]state.ThreadRecord, 0, len(byID))
	for _, rec := range byID {
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Loaded != out[j].Loaded {
			return out[i].Loaded
		}
		if !out[i].LastUsedAt.Equal(out[j].LastUsedAt) {
			return out[i].LastUsedAt.After(out[j].LastUsedAt)
		}
		return out[i].ThreadID < out[j].ThreadID
	})
	for i := range out {
		out[i].ListOrder = i
	}

	c.mu.Lock()
	c.cachedAt = c.now()
	c.cacheLimit = fetchLimit
	c.cachedList = append([]state.ThreadRecord(nil), out...)
	c.mu.Unlock()

	return out, nil
}

func (c *LiveCatalog) fetchLoadedSet(ctx context.Context, conn *Conn) map[string]bool {
	rawLoaded, err := conn.Call(ctx, "thread/loaded/list", map[string]any{})
	if err != nil {
		return map[string]bool{}
	}
	var resp struct {
		Data []string `json:"data"`
	}
	if err := json.Unmarshal(rawLoaded, &resp); err != nil {
		return map[string]bool{}
	}
	out := make(map[string]bool, len(resp.Data))
	for _, id := range resp.Data {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			out[trimmed] = true
		}
	}
	return out
}

func (c *LiveCatalog) readThread(ctx context.Context, conn *Conn, threadID string, loadedSet map[string]bool) (*state.ThreadRecord, error) {
	raw, err := conn.Call(ctx, "thread/read", map[string]any{"threadId": threadID})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Thread daemonThreadPayload `json:"thread"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	if isHiddenLiveThread(resp.Thread) {
		return nil, nil
	}
	rec := resp.Thread.toThreadRecord(loadedSet)
	if rec.ThreadID == "" {
		return nil, nil
	}
	return &rec, nil
}

type daemonThreadPayload struct {
	ID              string          `json:"id"`
	ForkedFromID    string          `json:"forkedFromId"`
	ParentThreadID  string          `json:"parentThreadId"`
	AgentRole       string          `json:"agentRole"`
	Source          json.RawMessage `json:"source"`
	Name            string          `json:"name"`
	Preview         string          `json:"preview"`
	CWD             string          `json:"cwd"`
	Model           string          `json:"model"`
	ModelProvider   string          `json:"modelProvider"`
	ReasoningEffort string          `json:"reasoningEffort"`
	Ephemeral       bool            `json:"ephemeral"`
	CreatedAt       int64           `json:"createdAt"`
	UpdatedAt       int64           `json:"updatedAt"`
	RecencyAt       int64           `json:"recencyAt"`
	Status          json.RawMessage `json:"status"`
}

func isSubagentSource(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
			lower := strings.ToLower(strings.TrimSpace(s))
			return strings.Contains(lower, "subagent") || lower == "exec" || lower == "mcp"
		}
		return false
	}
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			for k := range obj {
				if strings.EqualFold(strings.TrimSpace(k), "subagent") {
					return true
				}
			}
		}
	}
	return false
}

func isHiddenLiveThread(p daemonThreadPayload) bool {
	if strings.TrimSpace(p.ParentThreadID) != "" || strings.TrimSpace(p.AgentRole) != "" {
		return true
	}
	if isSubagentSource(p.Source) {
		return true
	}
	if p.Ephemeral && strings.TrimSpace(p.Name) == "" && strings.TrimSpace(p.Preview) == "" {
		return true
	}
	return false
}

func mergeLiveThreadWithFallback(existing, fb state.ThreadRecord) state.ThreadRecord {
	existing.Name = xutil.FirstNonEmpty(strings.TrimSpace(existing.Name), strings.TrimSpace(fb.Name))
	existing.PersistedName = xutil.FirstNonEmpty(strings.TrimSpace(existing.PersistedName), strings.TrimSpace(fb.PersistedName))
	existing.Preview = xutil.FirstNonEmpty(strings.TrimSpace(existing.Preview), strings.TrimSpace(fb.Preview))
	existing.FirstUserMessage = xutil.FirstNonEmpty(strings.TrimSpace(existing.FirstUserMessage), strings.TrimSpace(fb.FirstUserMessage))
	existing.WorkspaceKey = xutil.FirstNonEmpty(strings.TrimSpace(existing.WorkspaceKey), strings.TrimSpace(fb.WorkspaceKey))
	existing.CWD = xutil.FirstNonEmpty(strings.TrimSpace(existing.CWD), strings.TrimSpace(fb.CWD))
	existing.ExplicitModel = xutil.FirstNonEmpty(strings.TrimSpace(existing.ExplicitModel), strings.TrimSpace(fb.ExplicitModel))
	existing.ExplicitReasoningEffort = xutil.FirstNonEmpty(strings.TrimSpace(existing.ExplicitReasoningEffort), strings.TrimSpace(fb.ExplicitReasoningEffort))
	if existing.LastUsedAt.IsZero() && !fb.LastUsedAt.IsZero() {
		existing.LastUsedAt = fb.LastUsedAt
	}
	return existing
}

func (p daemonThreadPayload) toThreadRecord(loadedSet map[string]bool) state.ThreadRecord {
	id := strings.TrimSpace(p.ID)
	cwd := pathcanon.Native(p.CWD)
	loaded := loadedSet[id]
	runtimeStatus := parseDaemonRuntimeStatus(p.Status, loaded)
	if runtimeStatus != nil && runtimeStatus.IsLoaded() {
		loaded = true
	}
	ts := p.RecencyAt
	if ts <= 0 {
		ts = p.UpdatedAt
	}
	if ts <= 0 {
		ts = p.CreatedAt
	}
	var lastUsedAt time.Time
	if ts > 0 {
		lastUsedAt = time.Unix(ts, 0).UTC()
	}
	rec := state.ThreadRecord{
		ThreadID:                id,
		ForkedFromID:            strings.TrimSpace(p.ForkedFromID),
		Name:                    strings.TrimSpace(p.Name),
		PersistedName:           strings.TrimSpace(p.Name),
		Preview:                 strings.TrimSpace(p.Preview),
		WorkspaceKey:            cwd,
		CWD:                     cwd,
		Loaded:                  loaded,
		RuntimeStatus:           runtimeStatus,
		ExplicitModel:           strings.TrimSpace(p.Model),
		ExplicitReasoningEffort: strings.TrimSpace(p.ReasoningEffort),
		LastUsedAt:              lastUsedAt,
	}
	if runtimeStatus != nil {
		rec.State = runtimeStatus.LegacyState()
	} else if loaded {
		rec.State = "idle"
	} else {
		rec.State = "notLoaded"
	}
	return rec
}

func parseDaemonRuntimeStatus(raw json.RawMessage, loaded bool) *agentproto.ThreadRuntimeStatus {
	var parsed struct {
		Type        string   `json:"type"`
		ActiveFlags []string `json:"activeFlags"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &parsed)
	}
	kind := agentproto.NormalizeThreadRuntimeStatusType(parsed.Type)
	if strings.TrimSpace(parsed.Type) == "" {
		if loaded {
			kind = agentproto.ThreadRuntimeStatusTypeIdle
		} else {
			kind = agentproto.ThreadRuntimeStatusTypeNotLoaded
		}
	}
	flags := make([]agentproto.ThreadActiveFlag, 0, len(parsed.ActiveFlags))
	for _, flag := range parsed.ActiveFlags {
		if norm := agentproto.NormalizeThreadActiveFlag(flag); norm != "" {
			flags = append(flags, norm)
		}
	}
	return &agentproto.ThreadRuntimeStatus{
		Type:        kind,
		ActiveFlags: flags,
	}
}
