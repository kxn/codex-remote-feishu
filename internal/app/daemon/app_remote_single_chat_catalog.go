package daemon

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
)

// existingNodeStoreNoAppLock returns an already opened node store without acquiring a.mu.
func (a *App) existingNodeStoreNoAppLock() *team.Store {
	if a == nil {
		return nil
	}
	if tr := a.activeTeamRuntime(); tr != nil && tr.Store != nil {
		return tr.Store
	}
	a.nodeStoreMu.Lock()
	defer a.nodeStoreMu.Unlock()
	return a.nodeStore
}

func (a *App) ensureSingleChatExchange() *exchange.LocalCASStore {
	if a == nil {
		return nil
	}
	if tr := a.activeTeamRuntime(); tr != nil && tr.Exchange != nil {
		return tr.Exchange
	}
	a.singleChatExchangeMu.Lock()
	defer a.singleChatExchangeMu.Unlock()
	if a.singleChatExchange != nil {
		return a.singleChatExchange
	}
	store, err := a.openNodesStoreForAdmin()
	if err != nil || store == nil {
		return nil
	}
	stateDir := strings.TrimSpace(a.snapshotHeadlessRuntime().Paths.StateDir)
	if stateDir == "" {
		return nil
	}
	exchCfg := a.loadAdminConfigOrDefault().Config.NodeHub.Exchange
	casStore, err := exchange.NewLocalCASStore(store, filepath.Join(stateDir, "exchange"), exchCfg)
	if err != nil {
		log.Printf("single-chat exchange store init failed: %v", err)
		return nil
	}
	a.singleChatExchange = casStore
	return casStore
}

func (a *App) clearSingleChatExchange() {
	if a == nil {
		return
	}
	a.singleChatExchangeMu.Lock()
	a.singleChatExchange = nil
	a.singleChatExchangeMu.Unlock()
}

func (a *App) ensureNodeHubExchange(srv *nodehub.Server) {
	if a == nil || srv == nil {
		return
	}
	srv.AttachExchangeRoutes(func(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
		exchange.MountNodeRoutes(mux, wrap, appExchangeObjectStore{app: a})
	})
}

type appExchangeObjectStore struct {
	app *App
}

func (s appExchangeObjectStore) backing() exchange.ObjectStore {
	if s.app == nil {
		return nil
	}
	if tr := s.app.activeTeamRuntime(); tr != nil && tr.Exchange != nil {
		return tr.Exchange
	}
	if exch := s.app.ensureSingleChatExchange(); exch != nil {
		return exch
	}
	return nil
}

func (s appExchangeObjectStore) Driver() string {
	if b := s.backing(); b != nil {
		return b.Driver()
	}
	return "local"
}

func (s appExchangeObjectStore) Put(ctx context.Context, meta exchange.PutMeta, r io.Reader) (*exchange.StoredObjectMeta, error) {
	b := s.backing()
	if b == nil {
		return nil, fmt.Errorf("exchange store unavailable")
	}
	return b.Put(ctx, meta, r)
}

func (s appExchangeObjectStore) Open(ctx context.Context, objectID string) (io.ReadCloser, *exchange.StoredObjectMeta, error) {
	b := s.backing()
	if b == nil {
		return nil, nil, exchange.ErrNotFound
	}
	return b.Open(ctx, objectID)
}

func (s appExchangeObjectStore) Head(ctx context.Context, objectID string) (*exchange.StoredObjectMeta, error) {
	b := s.backing()
	if b == nil {
		return nil, exchange.ErrNotFound
	}
	return b.Head(ctx, objectID)
}

func (s appExchangeObjectStore) Delete(ctx context.Context, objectID string) error {
	b := s.backing()
	if b == nil {
		return exchange.ErrNotFound
	}
	return b.Delete(ctx, objectID)
}

func (s appExchangeObjectStore) Pin(ctx context.Context, objectID string, pinned bool) (*exchange.StoredObjectMeta, error) {
	b := s.backing()
	if b == nil {
		return nil, exchange.ErrNotFound
	}
	return b.Pin(ctx, objectID, pinned)
}

func (s appExchangeObjectStore) List(ctx context.Context, projectID, scope string, limit int) ([]exchange.StoredObjectMeta, error) {
	b := s.backing()
	if b == nil {
		return nil, nil
	}
	return b.List(ctx, projectID, scope, limit)
}

func (s appExchangeObjectStore) ExtendExpiryAtLeast(ctx context.Context, objectID string, minExpiresAt time.Time) error {
	b := s.backing()
	if b == nil {
		return nil
	}
	return b.ExtendExpiryAtLeast(ctx, objectID, minExpiresAt)
}

func (s appExchangeObjectStore) UsageStats(ctx context.Context) (*exchange.StorageUsage, error) {
	b := s.backing()
	if b == nil {
		return &exchange.StorageUsage{Driver: "local"}, nil
	}
	return b.UsageStats(ctx)
}

func (s appExchangeObjectStore) RunGC(ctx context.Context, now time.Time) (*exchange.GCReport, error) {
	b := s.backing()
	if b == nil {
		return &exchange.GCReport{}, nil
	}
	return b.RunGC(ctx, now)
}

func (a *App) refreshLocalNodeCapabilitiesCache(ctx context.Context, force bool) {
	if a == nil {
		return
	}
	now := time.Now().UTC()
	if !force {
		a.localCapCacheMu.RLock()
		cached := a.localCapCache
		cachedAt := a.localCapCachedAt
		a.localCapCacheMu.RUnlock()
		if cached != nil && !cachedAt.IsZero() && now.Sub(cachedAt) < localCapCacheTTL {
			return
		}
	}
	capSummary := a.probeLocalNodeCapabilities(ctx)
	a.localCapCacheMu.Lock()
	a.localCapCache = &capSummary
	a.localCapCachedAt = now
	a.localCapCacheMu.Unlock()
}

func (a *App) updateLocalNodeCapabilitiesCache(capSummary team.NodeCapabilitySummary) {
	if a == nil {
		return
	}
	a.localCapCacheMu.Lock()
	copyCap := capSummary
	a.localCapCache = &copyCap
	a.localCapCachedAt = time.Now().UTC()
	a.localCapCacheMu.Unlock()
}

type daemonNodeCatalogProvider struct {
	app *App
}

func hubProviderCapabilities(mp config.ModelProviderConfig) orchestrator.HubProviderCapabilities {
	return orchestrator.HubProviderCapabilities{
		ID:                mp.ID,
		Protocol:          mp.Protocol,
		HasAPIKey:         strings.TrimSpace(mp.APIKey) != "",
		SupportedBackends: config.ModelProviderSupportedBackends(mp.Protocol),
	}
}

func (p daemonNodeCatalogProvider) HubProvider(id string) orchestrator.HubProviderCapabilities {
	loaded, err := p.app.loadAdminConfig()
	if err != nil {
		return orchestrator.HubProviderCapabilities{}
	}
	mp, _ := config.FindModelProvider(loaded.Config.ModelProviders, id)
	return hubProviderCapabilities(mp)
}

func (p daemonNodeCatalogProvider) ListNodes() []orchestrator.NodeOptionInfo {
	if p.app == nil {
		return nil
	}
	out := []orchestrator.NodeOptionInfo{p.app.localNodeOptionInfo()}
	store := p.app.existingNodeStoreNoAppLock()
	if store == nil {
		return out
	}
	records, err := store.ListNodes(context.Background())
	if err != nil {
		return out
	}
	nh := p.app.activeNodeHub()
	hubVersion := strings.TrimSpace(p.app.serverIdentity.Version)
	hubFP := p.app.localNodeBuildFingerprint()
	for _, rec := range records {
		nid := team.NormalizeNodeID(rec.ID)
		if nid == "" || nid == team.LocalNodeID {
			continue
		}
		out = append(out, p.app.remoteNodeOptionInfoFromRecord(rec, nh, hubVersion, hubFP))
	}
	return out
}

func (p daemonNodeCatalogProvider) GetNode(nodeID string) (orchestrator.NodeOptionInfo, bool) {
	if p.app == nil {
		return orchestrator.NodeOptionInfo{}, false
	}
	nid := team.NormalizeNodeID(nodeID)
	if nid == "" || nid == team.LocalNodeID {
		return p.app.localNodeOptionInfo(), true
	}
	store := p.app.existingNodeStoreNoAppLock()
	if store == nil {
		return orchestrator.NodeOptionInfo{}, false
	}
	rec, err := store.GetNode(context.Background(), nid)
	if err != nil {
		return orchestrator.NodeOptionInfo{}, false
	}
	return p.app.remoteNodeOptionInfoFromRecord(
		rec,
		p.app.activeNodeHub(),
		strings.TrimSpace(p.app.serverIdentity.Version),
		p.app.localNodeBuildFingerprint(),
	), true
}

func (a *App) localNodeOptionInfo() orchestrator.NodeOptionInfo {
	info := orchestrator.NodeOptionInfo{
		ID:                   team.LocalNodeID,
		DisplayName:          "本机",
		OS:                   runtime.GOOS,
		Online:               true,
		DefaultWorkspaceRoot: resolveLocalDefaultWorkspaceRoot(),
		CompatibilityStatus:  string(team.NodeCompatibilityCompatible),
	}
	a.localCapCacheMu.RLock()
	cached := a.localCapCache
	a.localCapCacheMu.RUnlock()
	if cached != nil {
		if strings.TrimSpace(cached.DefaultWorkspaceRoot) != "" {
			info.DefaultWorkspaceRoot = strings.TrimSpace(cached.DefaultWorkspaceRoot)
		}
		info.Backends = append([]string(nil), cached.Backends...)
		info.BackendsDetail = nodeBackendOptions(cached.BackendsDetail)
	}
	return info
}

func (a *App) remoteNodeOptionInfoFromRecord(
	rec team.NodeRecord,
	nh *nodehub.Server,
	hubVersion string,
	hubFP string,
) orchestrator.NodeOptionInfo {
	nid := team.NormalizeNodeID(rec.ID)
	online := false
	if nh != nil {
		online = nh.Registry().IsOnline(nid)
	}
	compat, compatReason := nodeCompatibilityView(rec, hubVersion, hubFP)
	info := nodeCapabilitiesFromRecord(rec)
	info.Online = online
	info.CompatibilityStatus = string(compat)
	info.CompatibilityReason = compatReason
	return info
}

func nodeBackendOptions(detail []team.NodeBackendCapability) map[string]orchestrator.NodeBackendInfo {
	options := make(map[string]orchestrator.NodeBackendInfo, len(detail))
	for _, item := range detail {
		if backend := strings.ToLower(strings.TrimSpace(item.Backend)); backend != "" {
			options[backend] = orchestrator.NodeBackendInfo{Installed: item.Installed, Version: strings.TrimSpace(item.Version), Reason: strings.TrimSpace(item.Reason)}
		}
	}
	return options
}

func nodeCapabilitiesFromRecord(rec team.NodeRecord) orchestrator.NodeOptionInfo {
	detail := decodeNodeBackendsDetail(rec)
	var backends []string
	for _, item := range detail {
		if item.Installed {
			backends = append(backends, strings.ToLower(strings.TrimSpace(item.Backend)))
		}
	}
	return orchestrator.NodeOptionInfo{
		ID:                   team.NormalizeNodeID(rec.ID),
		DisplayName:          strings.TrimSpace(rec.DisplayName),
		OS:                   strings.TrimSpace(rec.OS),
		DefaultWorkspaceRoot: strings.TrimSpace(rec.DefaultWorkspaceRoot),
		Backends:             backends,
		BackendsDetail:       nodeBackendOptions(detail),
		LocalProfiles:        nodeLocalProfiles(rec),
	}
}

// Older agents may report names only. When details are available for a backend,
// they are authoritative, including explicitly unavailable profiles.
func nodeLocalProfiles(rec team.NodeRecord) map[string]map[string]bool {
	names, detail := decodeNodeLocalProfilesDetail(rec)
	if len(names) == 0 && len(detail) == 0 {
		return nil
	}
	profiles := make(map[string]map[string]bool)
	for b, list := range names {
		profiles[b] = make(map[string]bool)
		for _, name := range list {
			profiles[b][strings.TrimSpace(name)] = true
		}
	}
	for b, list := range detail {
		profiles[b] = make(map[string]bool)
		for _, entry := range list {
			for _, label := range []string{entry.ID, entry.Name} {
				if k := strings.TrimSpace(label); k != "" {
					profiles[b][k] = entry.Available
				}
			}
		}
	}
	return profiles
}
