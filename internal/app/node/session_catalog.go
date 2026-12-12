package node

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/antigravitystate"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/claudestate"
	"github.com/kxn/codex-remote-feishu/internal/codexdaemon"
	"github.com/kxn/codex-remote-feishu/internal/codexstate"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/core/threadcatalogcontract"
	"github.com/kxn/codex-remote-feishu/internal/deepseekstate"
	"github.com/kxn/codex-remote-feishu/internal/opencodestate"
	"github.com/kxn/codex-remote-feishu/internal/pathcanon"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

const (
	defaultCatalogWorkspaceLimit = 50
	defaultCatalogThreadLimit    = 50
	maxCatalogFetchLimit         = 400
)

// CatalogService exposes read-only persisted workspace and thread catalogs
// across the Edge Node's installed agent backends.
type CatalogService struct {
	logf        func(string, ...any)
	mu          sync.RWMutex
	overrides   map[agentproto.Backend]threadcatalogcontract.PersistedThreadCatalog
	liveCatalog *codexdaemon.LiveCatalog
}

// NewCatalogService constructs a CatalogService backed by the repo's 5 persisted
// thread catalog implementations.
func NewCatalogService(logf func(string, ...any)) *CatalogService {
	return &CatalogService{
		logf:      logf,
		overrides: map[agentproto.Backend]threadcatalogcontract.PersistedThreadCatalog{},
	}
}

// SetCatalogOverride injects a catalog implementation for backend (intended for tests).
func (s *CatalogService) SetCatalogOverride(backend agentproto.Backend, cat threadcatalogcontract.PersistedThreadCatalog) {
	if s == nil {
		return
	}
	norm := agentproto.NormalizeBackend(backend)
	s.mu.Lock()
	if s.overrides == nil {
		s.overrides = map[agentproto.Backend]threadcatalogcontract.PersistedThreadCatalog{}
	}
	if cat == nil {
		delete(s.overrides, norm)
	} else {
		s.overrides[norm] = cat
	}
	s.mu.Unlock()
}

// CatalogWorkspaces returns recently used workspace paths and timestamps for req.Backend.
func (s *CatalogService) CatalogWorkspaces(_ context.Context, req nodehub.CatalogWorkspacesRequest) (nodehub.CatalogWorkspacesResponse, error) {
	backend, ok := agentproto.ParseBackend(agentproto.Backend(req.Backend))
	if !ok {
		return nodehub.CatalogWorkspacesResponse{}, fmt.Errorf("unsupported backend %q", req.Backend)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultCatalogWorkspaceLimit
	}
	catalog, err := s.openCatalog(backend)
	if err != nil {
		return nodehub.CatalogWorkspacesResponse{}, err
	}
	if catalog == nil {
		return nodehub.CatalogWorkspacesResponse{Workspaces: map[string]time.Time{}}, nil
	}
	workspaces, err := catalog.RecentWorkspaces(limit)
	if err != nil {
		return nodehub.CatalogWorkspacesResponse{}, err
	}
	if workspaces == nil {
		workspaces = map[string]time.Time{}
	}
	return nodehub.CatalogWorkspacesResponse{Workspaces: workspaces}, nil
}

// CatalogThreads returns persisted threads for req.Backend, optionally filtered by
// thread_id or workspace_key.
func (s *CatalogService) CatalogThreads(_ context.Context, req nodehub.CatalogThreadsRequest) (nodehub.CatalogThreadsResponse, error) {
	backend, ok := agentproto.ParseBackend(agentproto.Backend(req.Backend))
	if !ok {
		return nodehub.CatalogThreadsResponse{}, fmt.Errorf("unsupported backend %q", req.Backend)
	}
	catalog, err := s.openCatalog(backend)
	if err != nil {
		return nodehub.CatalogThreadsResponse{}, err
	}
	if catalog == nil {
		return nodehub.CatalogThreadsResponse{Threads: []nodehub.CatalogThreadEntry{}}, nil
	}

	wsFilter := strings.TrimSpace(req.WorkspaceKey)
	wsCompare := pathcanon.CompareKey(wsFilter)
	threadID := strings.TrimSpace(req.ThreadID)
	if threadID != "" {
		rec, err := catalog.ThreadByID(threadID)
		if err != nil {
			return nodehub.CatalogThreadsResponse{}, err
		}
		if rec == nil || !threadMatchesWorkspace(*rec, wsFilter, wsCompare) {
			return nodehub.CatalogThreadsResponse{Threads: []nodehub.CatalogThreadEntry{}}, nil
		}
		hydrateExplicitCodexNames(backend, catalog, []state.ThreadRecord{*rec})
		return nodehub.CatalogThreadsResponse{
			Threads: []nodehub.CatalogThreadEntry{threadRecordToCatalogEntry(*rec)},
		}, nil
	}

	limit := req.Limit
	if limit <= 0 {
		limit = defaultCatalogThreadLimit
	}
	fetchLimit := limit
	if wsFilter != "" && fetchLimit < maxCatalogFetchLimit {
		fetchLimit *= 4
		if fetchLimit > maxCatalogFetchLimit {
			fetchLimit = maxCatalogFetchLimit
		}
	}

	records, err := catalog.RecentThreads(fetchLimit)
	if err != nil {
		return nodehub.CatalogThreadsResponse{}, err
	}

	filtered := make([]state.ThreadRecord, 0, min(len(records), limit))
	for _, rec := range records {
		if wsFilter != "" && !threadMatchesWorkspace(rec, wsFilter, wsCompare) {
			continue
		}
		filtered = append(filtered, rec)
		if len(filtered) >= limit {
			break
		}
	}
	hydrateExplicitCodexNames(backend, catalog, filtered)

	out := make([]nodehub.CatalogThreadEntry, 0, len(filtered))
	for _, rec := range filtered {
		out = append(out, threadRecordToCatalogEntry(rec))
	}
	return nodehub.CatalogThreadsResponse{Threads: out}, nil
}

// HandleCatalogWorkspacesRPC decodes and executes MethodCatalogWorkspaces.
func (s *CatalogService) HandleCatalogWorkspacesRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.CatalogWorkspacesRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	res, err := s.CatalogWorkspaces(ctx, req)
	if err != nil {
		return nil, &nodehub.RPCError{Code: "CATALOG_FAILED", Message: err.Error()}
	}
	return res, nil
}

// HandleCatalogThreadsRPC decodes and executes MethodCatalogThreads.
func (s *CatalogService) HandleCatalogThreadsRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.CatalogThreadsRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	res, err := s.CatalogThreads(ctx, req)
	if err != nil {
		return nil, &nodehub.RPCError{Code: "CATALOG_FAILED", Message: err.Error()}
	}
	return res, nil
}

func (s *CatalogService) openCatalog(backend agentproto.Backend) (threadcatalogcontract.PersistedThreadCatalog, error) {
	norm := agentproto.NormalizeBackend(backend)
	if s != nil {
		s.mu.RLock()
		override := s.overrides[norm]
		s.mu.RUnlock()
		if override != nil {
			return override, nil
		}
	}
	var logf func(string, ...any)
	if s != nil {
		logf = s.logf
	}

	switch norm {
	case agentproto.BackendCodex:
		cat, err := codexstate.NewDefaultSQLiteThreadCatalog(codexstate.SQLiteThreadCatalogOptions{Logf: logf})
		if err != nil || cat == nil {
			return nil, err
		}
		return cat, nil
	case agentproto.BackendCodexLive:
		if s != nil {
			s.mu.RLock()
			cached := s.liveCatalog
			s.mu.RUnlock()
			if cached != nil {
				return cached, nil
			}
		}
		fallback, err := codexstate.NewDefaultSQLiteThreadCatalog(codexstate.SQLiteThreadCatalogOptions{Logf: logf})
		if err != nil {
			fallback = nil
		}
		live := codexdaemon.NewLiveCatalog(func() (string, []string) {
			env := config.SupplementDetachedPATH(nil)
			if loaded, loadErr := config.LoadAppConfig(); loadErr == nil {
				if resolved, resErr := resolveNodeCodexBinary(env, loaded); resErr == nil && resolved != "" {
					return resolved, env
				}
				return loaded.Config.Wrapper.CodexRealBinary, env
			}
			return "", env
		}, fallback, logf)
		if s != nil {
			s.mu.Lock()
			if s.liveCatalog == nil {
				s.liveCatalog = live
			} else {
				live = s.liveCatalog
			}
			s.mu.Unlock()
		}
		return live, nil
	case agentproto.BackendClaude:
		cat := claudestate.NewSessionCatalog(claudestate.SessionCatalogOptions{Logf: logf})
		if cat == nil {
			return nil, nil
		}
		return cat, nil
	case agentproto.BackendOpenCode:
		cat, err := opencodestate.NewDefaultSQLiteThreadCatalog(opencodestate.SQLiteThreadCatalogOptions{Logf: logf})
		if err != nil || cat == nil {
			return nil, err
		}
		return cat, nil
	case agentproto.BackendAntigravity:
		var stateDBPath string
		if loaded, err := config.LoadAppConfig(); err == nil {
			stateDBPath = loaded.Config.Antigravity.StateDBPath
		}
		cat, err := antigravitystate.NewDefaultSQLiteThreadCatalog(stateDBPath, antigravitystate.SQLiteThreadCatalogOptions{Logf: logf})
		if err != nil || cat == nil {
			return nil, err
		}
		return cat, nil
	case agentproto.BackendDeepSeek:
		var homeDir string
		if loaded, err := config.LoadAppConfig(); err == nil {
			homeDir = loaded.Config.DeepSeek.HomeDir
		}
		cat := deepseekstate.NewDefaultThreadCatalog(homeDir, deepseekstate.CatalogOptions{Logf: logf})
		if cat == nil {
			return nil, nil
		}
		return cat, nil
	default:
		return nil, fmt.Errorf("unsupported catalog backend %q", backend)
	}
}

func hydrateExplicitCodexNames(backend agentproto.Backend, catalog threadcatalogcontract.PersistedThreadCatalog, records []state.ThreadRecord) {
	norm := agentproto.NormalizeBackend(backend)
	if (norm != agentproto.BackendCodex && norm != agentproto.BackendCodexLive) || len(records) == 0 {
		return
	}
	expCat, ok := catalog.(threadcatalogcontract.ExplicitThreadNameCatalog)
	if !ok {
		return
	}
	ids := make([]string, 0, len(records))
	for _, r := range records {
		if strings.TrimSpace(r.ThreadID) != "" {
			ids = append(ids, r.ThreadID)
		}
	}
	if len(ids) == 0 {
		return
	}
	names, err := expCat.ExplicitThreadNames(ids)
	if err != nil || len(names) == 0 {
		return
	}
	for i := range records {
		if explicit := strings.TrimSpace(names[records[i].ThreadID]); explicit != "" {
			records[i].PersistedName = explicit
		}
	}
}

func threadMatchesWorkspace(rec state.ThreadRecord, rawFilter, compareFilter string) bool {
	if rawFilter == "" {
		return true
	}
	for _, cand := range []string{rec.WorkspaceKey, rec.CWD} {
		trimmed := strings.TrimSpace(cand)
		if trimmed == "" {
			continue
		}
		if trimmed == rawFilter || strings.EqualFold(trimmed, rawFilter) {
			return true
		}
		if compareFilter != "" && pathcanon.CompareKey(trimmed) == compareFilter {
			return true
		}
	}
	return false
}

func threadRecordToCatalogEntry(rec state.ThreadRecord) nodehub.CatalogThreadEntry {
	stateStr := strings.TrimSpace(rec.State)
	if stateStr == "" && rec.RuntimeStatus != nil {
		stateStr = strings.TrimSpace(rec.RuntimeStatus.LegacyState())
	}
	return nodehub.CatalogThreadEntry{
		ThreadID:             rec.ThreadID,
		Name:                 xutil.FirstNonEmpty(strings.TrimSpace(rec.PersistedName), strings.TrimSpace(rec.Name)),
		Preview:              rec.Preview,
		FirstUserMessage:     rec.FirstUserMessage,
		LastUserMessage:      rec.LastUserMessage,
		LastAssistantMessage: rec.LastAssistantMessage,
		WorkspaceKey:         rec.WorkspaceKey,
		CWD:                  rec.CWD,
		State:                stateStr,
		ExplicitModel:        rec.ExplicitModel,
		ExplicitReasoning:    rec.ExplicitReasoningEffort,
		LastUsedAt:           rec.LastUsedAt,
		Loaded:               rec.Loaded,
	}
}
