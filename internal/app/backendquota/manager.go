package backendquota

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

const (
	DefaultTTL            = 5 * time.Minute
	DefaultFailureBackoff = 60 * time.Second
	DefaultProbeTimeout   = 12 * time.Second
)

type cacheEntry struct {
	snapshot      *agentproto.AccountQuotaSnapshot
	updatedAt     time.Time
	lastAttemptAt time.Time
	lastSucceeded bool
	inFlight      bool
}

// Manager coordinates passive updates, 5-minute TTL caching, and non-blocking
// active quota probes behind the unified Provider interface.
type Manager struct {
	mu                sync.Mutex
	providers         map[agentproto.Backend]Provider
	cache             map[string]*cacheEntry
	inFlightByBackend map[agentproto.Backend]int
	ttl               time.Duration
	failureBackoff    time.Duration
	probeTimeout      time.Duration
	now               func() time.Time
}

// Option customizes a Manager instance.
type Option func(*Manager)

// WithProviders replaces the registered providers.
func WithProviders(providers ...Provider) Option {
	return func(m *Manager) {
		m.providers = make(map[agentproto.Backend]Provider, len(providers))
		for _, provider := range providers {
			if provider == nil {
				continue
			}
			m.providers[provider.Backend()] = provider
		}
	}
}

// WithTTL overrides the freshness TTL for cached active snapshots.
func WithTTL(ttl time.Duration) Option {
	return func(m *Manager) {
		if ttl > 0 {
			m.ttl = ttl
		}
	}
}

// WithFailureBackoff overrides the retry backoff after failed active probes.
func WithFailureBackoff(backoff time.Duration) Option {
	return func(m *Manager) {
		if backoff > 0 {
			m.failureBackoff = backoff
		}
	}
}

// WithProbeTimeout overrides the timeout applied to each active probe.
func WithProbeTimeout(timeout time.Duration) Option {
	return func(m *Manager) {
		if timeout > 0 {
			m.probeTimeout = timeout
		}
	}
}

// WithClock overrides the clock used for TTL, backoff, and expiration checks.
func WithClock(now func() time.Time) Option {
	return func(m *Manager) {
		if now != nil {
			m.now = now
		}
	}
}

// NewManager creates a Manager with the provided options.
func NewManager(opts ...Option) *Manager {
	m := &Manager{
		providers:         make(map[agentproto.Backend]Provider),
		cache:             make(map[string]*cacheEntry),
		inFlightByBackend: make(map[agentproto.Backend]int),
		ttl:               DefaultTTL,
		failureBackoff:    DefaultFailureBackoff,
		probeTimeout:      DefaultProbeTimeout,
		now:               func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// NewDefaultManager creates a Manager registered with the default Codex,
// Antigravity, and Claude providers.
func NewDefaultManager(opts ...Option) *Manager {
	allOpts := append([]Option{WithProviders(DefaultProviders()...)}, opts...)
	return NewManager(allOpts...)
}

func (m *Manager) lookupProviderAndKey(target Target, pctx ProbeContext) (Provider, string) {
	if m == nil {
		return nil, ""
	}
	backend, ok := agentproto.ParseBackend(target.Backend)
	if !ok {
		return nil, ""
	}
	provider := m.providers[backend]
	if provider == nil {
		return nil, ""
	}
	target.Backend = backend
	key := strings.TrimSpace(provider.CacheKey(target, pctx))
	if key == "" {
		return nil, ""
	}
	return provider, key
}

// ObservePassive merges a passively observed quota snapshot into the backend cache
// and marks the entry fresh so active polling is suppressed during the TTL window.
func (m *Manager) ObservePassive(target Target, pctx ProbeContext, patch *agentproto.AccountQuotaSnapshot) {
	if m == nil || patch == nil {
		return
	}
	normPatch := agentproto.NormalizeAccountQuotaSnapshot(patch)
	if normPatch == nil {
		return
	}
	provider, key := m.lookupProviderAndKey(target, pctx)
	if provider == nil || key == "" {
		return
	}
	if provider.RefreshMode() != RefreshModePassiveOnly && provider.RefreshMode() != RefreshModeActiveAndPassive {
		return
	}
	now := m.nowTime()

	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.ensureEntryLocked(key)
	entry.snapshot = agentproto.MergeAccountQuotaSnapshot(entry.snapshot, normPatch)
	entry.updatedAt = now
	entry.lastAttemptAt = now
	entry.lastSucceeded = true
}

// GetOrScheduleRefresh returns the currently cached displayable quota snapshot
// (with expired windows pruned) without blocking, and schedules an asynchronous
// refresh when the provider supports active probing and the entry is stale.
func (m *Manager) GetOrScheduleRefresh(ctx context.Context, target Target, pctx ProbeContext) *agentproto.AccountQuotaSnapshot {
	if m == nil {
		return nil
	}
	provider, key := m.lookupProviderAndKey(target, pctx)
	if provider == nil || key == "" {
		return nil
	}
	now := m.nowTime()

	m.mu.Lock()
	entry := m.ensureEntryLocked(key)
	pruned := agentproto.PruneExpiredAccountQuotaWindows(entry.snapshot, now)
	if provider.RefreshMode().SupportsActive() && !pctx.ActiveRefreshDisabled {
		m.maybeStartRefreshLocked(ctx, provider, target, pctx, key, entry, now)
	}
	m.mu.Unlock()

	if !pruned.HasDisplayableQuota() {
		return nil
	}
	return pruned
}

// ScheduleRefreshIfStale warms or refreshes an active provider cache entry asynchronously.
func (m *Manager) ScheduleRefreshIfStale(ctx context.Context, target Target, pctx ProbeContext) {
	if m == nil {
		return
	}
	provider, key := m.lookupProviderAndKey(target, pctx)
	if provider == nil || key == "" || !provider.RefreshMode().SupportsActive() || pctx.ActiveRefreshDisabled {
		return
	}
	now := m.nowTime()

	m.mu.Lock()
	entry := m.ensureEntryLocked(key)
	m.maybeStartRefreshLocked(ctx, provider, target, pctx, key, entry, now)
	m.mu.Unlock()
}

// Invalidate removes cached quota entries for a backend (or a specific profile ID).
func (m *Manager) Invalidate(backend agentproto.Backend, profileID string) {
	if m == nil {
		return
	}
	normBackend, ok := agentproto.ParseBackend(backend)
	if !ok {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	profileID = strings.TrimSpace(profileID)
	if profileID != "" {
		if provider := m.providers[normBackend]; provider != nil {
			if key := strings.TrimSpace(provider.CacheKey(Target{Backend: normBackend, ProfileID: profileID}, ProbeContext{})); key != "" {
				delete(m.cache, key)
				return
			}
		}
	}
	prefix := string(normBackend) + ":"
	for key := range m.cache {
		if key == string(normBackend) || strings.HasPrefix(key, prefix) {
			delete(m.cache, key)
		}
	}
}

// HasInFlight reports whether at least one active quota probe is running for backend.
func (m *Manager) HasInFlight(backend agentproto.Backend) bool {
	if m == nil {
		return false
	}
	normBackend, ok := agentproto.ParseBackend(backend)
	if !ok {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inFlightByBackend[normBackend] > 0
}

func (m *Manager) ensureEntryLocked(key string) *cacheEntry {
	if m.cache == nil {
		m.cache = make(map[string]*cacheEntry)
	}
	entry := m.cache[key]
	if entry == nil {
		entry = &cacheEntry{}
		m.cache[key] = entry
	}
	return entry
}

func (m *Manager) maybeStartRefreshLocked(
	ctx context.Context,
	provider Provider,
	target Target,
	pctx ProbeContext,
	key string,
	entry *cacheEntry,
	now time.Time,
) {
	if entry.inFlight {
		return
	}
	fresh := !entry.updatedAt.IsZero() &&
		entry.lastSucceeded &&
		now.Sub(entry.updatedAt) < m.ttl &&
		!hasExpiredWindow(entry.snapshot, now)
	if fresh {
		return
	}
	if !entry.lastAttemptAt.IsZero() && now.Sub(entry.lastAttemptAt) < m.failureBackoff {
		return
	}
	entry.inFlight = true
	backend := provider.Backend()
	m.inFlightByBackend[backend]++

	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	probeCtx, cancel := context.WithTimeout(baseCtx, m.probeTimeout)

	go func() {
		defer cancel()
		snap, err := provider.Fetch(probeCtx, target, pctx)
		finishedAt := m.nowTime()

		m.mu.Lock()
		defer m.mu.Unlock()
		if current := m.inFlightByBackend[backend]; current <= 1 {
			delete(m.inFlightByBackend, backend)
		} else {
			m.inFlightByBackend[backend] = current - 1
		}
		currentEntry := m.ensureEntryLocked(key)
		currentEntry.inFlight = false
		currentEntry.lastAttemptAt = finishedAt
		if err != nil {
			currentEntry.lastSucceeded = false
			return
		}
		currentEntry.lastSucceeded = true
		currentEntry.updatedAt = finishedAt
		if snap == nil {
			currentEntry.snapshot = nil
			return
		}
		currentEntry.snapshot = agentproto.NormalizeAccountQuotaSnapshot(snap)
	}()
}

func (m *Manager) nowTime() time.Time {
	if m != nil && m.now != nil {
		return m.now().UTC()
	}
	return time.Now().UTC()
}

func hasExpiredWindow(snapshot *agentproto.AccountQuotaSnapshot, now time.Time) bool {
	if snapshot == nil {
		return false
	}
	nowUTC := now.UTC()
	for _, grp := range snapshot.Groups {
		for _, win := range grp.Windows {
			if win.ResetsAt != nil && !win.ResetsAt.After(nowUTC) {
				return true
			}
		}
	}
	return false
}
