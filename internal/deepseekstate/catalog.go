package deepseekstate

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const maxProjCacheFileBytes = 2 << 20 // 2 MiB guard against malformed/unexpected huge cache files

type CatalogOptions struct {
	HomeDir string
	Env     []string
	Logf    func(string, ...any)
}

type ThreadCatalog struct {
	sessionsDir string
	logf        func(string, ...any)
}

func NewDefaultThreadCatalog(configuredHomeDir string, opts CatalogOptions) *ThreadCatalog {
	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		env := opts.Env
		if len(env) == 0 {
			env = os.Environ()
		}
		homeDir = config.ResolveDeepSeekHomeDir(env, configuredHomeDir)
	}
	if homeDir == "" {
		return nil
	}
	sessionsDir := filepath.Join(homeDir, "storages", "session_projcache", "sessions")
	return NewThreadCatalog(sessionsDir, opts.Logf)
}

func NewThreadCatalog(sessionsDir string, logf func(string, ...any)) *ThreadCatalog {
	sessionsDir = strings.TrimSpace(sessionsDir)
	if sessionsDir == "" {
		return nil
	}
	if logf == nil {
		logf = log.Printf
	}
	return &ThreadCatalog{
		sessionsDir: filepath.Clean(sessionsDir),
		logf:        logf,
	}
}

type projCacheEnvelope struct {
	Record *projCacheRecord `json:"record"`
}

type projCacheRecord struct {
	Identity *projCacheIdentity `json:"identity"`
	Rows     *projCacheRows     `json:"rows"`
}

type projCacheIdentity struct {
	CreatedAt int64  `json:"createdAt"`
	CWD       string `json:"cwd"`
	Origin    string `json:"origin"`
}

type projCacheRows struct {
	Title      *projCacheTitleRow      `json:"title"`
	TitleInput *projCacheTitleInputRow `json:"titleInput"`
	Subagent   *projCacheSubagentRow   `json:"subagent"`
}

type projCacheSubagentRow struct {
	Val *projCacheSubagentVal `json:"val"`
}

type projCacheSubagentVal struct {
	Identity *projCacheSubagentIdentity `json:"identity"`
}

type projCacheSubagentIdentity struct {
	Mode string `json:"mode"`
}

type projCacheTitleRow struct {
	Val string `json:"val"`
}

type projCacheTitleInputRow struct {
	Val *projCacheTitleInputVal `json:"val"`
}

type projCacheTitleInputVal struct {
	First *projCacheTitleFirst `json:"first"`
	Count int                  `json:"count"`
}

type projCacheTitleFirst struct {
	Text string `json:"text"`
}

func (c *ThreadCatalog) RecentThreads(limit int) ([]state.ThreadRecord, error) {
	if c == nil || c.sessionsDir == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	records, err := c.scanAll()
	if err != nil {
		return nil, err
	}
	sortThreadsNewestFirst(records)
	if len(records) > limit {
		records = records[:limit]
	}
	return records, nil
}

func (c *ThreadCatalog) RecentWorkspaces(limit int) (map[string]time.Time, error) {
	if c == nil || c.sessionsDir == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	records, err := c.scanAll()
	if err != nil {
		return nil, err
	}
	sortThreadsNewestFirst(records)
	workspaces := make(map[string]time.Time, min(limit, len(records)))
	for _, rec := range records {
		if rec.WorkspaceKey == "" {
			continue
		}
		if cur, ok := workspaces[rec.WorkspaceKey]; !ok || rec.LastUsedAt.After(cur) {
			workspaces[rec.WorkspaceKey] = rec.LastUsedAt
		}
		if len(workspaces) >= limit {
			break
		}
	}
	return workspaces, nil
}

func (c *ThreadCatalog) ThreadByID(threadID string) (*state.ThreadRecord, error) {
	if c == nil || c.sessionsDir == "" {
		return nil, nil
	}
	threadID = strings.TrimSpace(threadID)
	if threadID == "" || strings.ContainsAny(threadID, `/\`) || threadID == "." || threadID == ".." {
		return nil, nil
	}
	path := filepath.Join(c.sessionsDir, threadID+".json")
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, nil
	}
	rec := c.readEntry(threadID, path, info)
	return rec, nil
}

func (c *ThreadCatalog) scanAll() ([]state.ThreadRecord, error) {
	entries, err := os.ReadDir(c.sessionsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]state.ThreadRecord, 0, min(len(entries), 128))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		threadID := strings.TrimSuffix(entry.Name(), ".json")
		if strings.TrimSpace(threadID) == "" {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || info.IsDir() {
			continue
		}
		rec := c.readEntry(threadID, filepath.Join(c.sessionsDir, entry.Name()), info)
		if rec == nil {
			continue
		}
		out = append(out, *rec)
	}
	return out, nil
}

func (c *ThreadCatalog) readEntry(threadID, path string, info os.FileInfo) *state.ThreadRecord {
	if info != nil && info.Size() > maxProjCacheFileBytes {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var env projCacheEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Record == nil || env.Record.Identity == nil {
		return nil
	}
	ident := env.Record.Identity
	if strings.EqualFold(strings.TrimSpace(ident.Origin), "subagent") {
		return nil
	}
	if env.Record.Rows != nil && env.Record.Rows.Subagent != nil && env.Record.Rows.Subagent.Val != nil && env.Record.Rows.Subagent.Val.Identity != nil {
		return nil
	}
	cwd := strings.TrimSpace(ident.CWD)
	workspaceKey := state.ResolveWorkspaceKey(cwd)
	if workspaceKey == "" || state.IsInternalTeamWorkspacePath(workspaceKey) || state.IsInternalTeamWorkspacePath(cwd) ||
		state.IsInternalProbeWorkspacePath(workspaceKey) || state.IsInternalProbeWorkspacePath(cwd) {
		return nil
	}
	var title, preview string
	if env.Record.Rows != nil {
		if env.Record.Rows.Title != nil {
			title = strings.TrimSpace(env.Record.Rows.Title.Val)
		}
		if env.Record.Rows.TitleInput != nil && env.Record.Rows.TitleInput.Val != nil && env.Record.Rows.TitleInput.Val.First != nil {
			preview = strings.TrimSpace(env.Record.Rows.TitleInput.Val.First.Text)
		}
	}
	if preview == "" {
		preview = title
	}
	preview = truncateRunes(preview, 120)
	if title == "" {
		title = truncateRunes(preview, 80)
	}
	if title == "" {
		title = threadID
	}

	var lastUsed time.Time
	if info != nil {
		lastUsed = info.ModTime().UTC()
	}
	if ident.CreatedAt > 0 {
		created := time.UnixMilli(ident.CreatedAt).UTC()
		if lastUsed.IsZero() || created.After(lastUsed) {
			lastUsed = created
		}
	}

	return &state.ThreadRecord{
		ThreadID:      threadID,
		Name:          xutil.FirstNonEmpty(title, preview),
		Preview:       preview,
		WorkspaceKey:  workspaceKey,
		CWD:           workspaceKey,
		State:         string(agentproto.ThreadRuntimeStatusTypeNotLoaded),
		RuntimeStatus: &agentproto.ThreadRuntimeStatus{Type: agentproto.ThreadRuntimeStatusTypeNotLoaded},
		Loaded:        false,
		Archived:      false,
		LastUsedAt:    lastUsed,
	}
}

func sortThreadsNewestFirst(records []state.ThreadRecord) {
	sort.SliceStable(records, func(i, j int) bool {
		if !records[i].LastUsedAt.Equal(records[j].LastUsedAt) {
			return records[i].LastUsedAt.After(records[j].LastUsedAt)
		}
		return records[i].ThreadID > records[j].ThreadID
	})
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 || s == "" || utf8.RuneCountInString(s) <= max {
		return s
	}
	count := 0
	for i := range s {
		if count == max {
			return strings.TrimSpace(s[:i])
		}
		count++
	}
	return s
}
