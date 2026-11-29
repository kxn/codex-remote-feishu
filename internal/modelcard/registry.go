package modelcard

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

// DefaultRemoteURL is the GitHub raw endpoint caching synced model cards.
const DefaultRemoteURL = "https://raw.githubusercontent.com/kxn/codex-remote-feishu/main/internal/modelcard/modelcards.json"

const (
	cacheFileName      = "modelcards-cache.json"
	maxRemoteBodyBytes = 4 << 20
)

//go:embed modelcards.json overrides.json
var embeddedFS embed.FS

type diskCachePayload struct {
	ETag      string   `json:"etag,omitempty"`
	FetchedAt string   `json:"fetchedAt,omitempty"`
	Snapshot  Snapshot `json:"snapshot"`
}

// Store holds embedded, locally cached, and override model cards with three-tier precedence:
// local overrides.json -> cached remote snapshot -> embedded baseline snapshot.
type Store struct {
	stateDir   string
	remoteURL  string
	httpClient *http.Client

	mu        sync.RWMutex
	overrides []Card
	snap      Snapshot
	etag      string
}

var (
	defaultStoreMu sync.RWMutex
	defaultStore   *Store
	embeddedInit   sync.Once
	embeddedSnap   Snapshot
)

// SetDefaultStore sets the active process-wide Store used by DefaultLookup/DefaultSnapshot.
func SetDefaultStore(s *Store) {
	defaultStoreMu.Lock()
	defaultStore = s
	defaultStoreMu.Unlock()
}

// DefaultSnapshot returns the active store's snapshot or the embedded fallback.
func DefaultSnapshot() Snapshot {
	defaultStoreMu.RLock()
	s := defaultStore
	defaultStoreMu.RUnlock()
	if s != nil {
		return s.Snapshot()
	}
	return embeddedFallbackSnapshot()
}

// DefaultLookup resolves rawModel against the active store or embedded fallback.
func DefaultLookup(rawModel string) LookupResult {
	return LookupInSnapshot(DefaultSnapshot(), rawModel)
}

func loadEmbeddedSnapshots() (base Snapshot, overrides []Card) {
	if raw, err := embeddedFS.ReadFile("overrides.json"); err == nil {
		var ov Snapshot
		if json.Unmarshal(raw, &ov) == nil && ov.SchemaVersion == 1 {
			overrides = ov.Cards
		}
	}
	if raw, err := embeddedFS.ReadFile("modelcards.json"); err == nil {
		var parsed Snapshot
		if json.Unmarshal(raw, &parsed) == nil && validateSnapshot(parsed) == nil {
			base = parsed
		}
	}
	if base.SchemaVersion == 0 {
		base.SchemaVersion = 1
		base.Source = "embedded-overrides"
	}
	base.Cards = mergeCards(base.Cards, overrides)
	return base, overrides
}

func embeddedFallbackSnapshot() Snapshot {
	embeddedInit.Do(func() {
		embeddedSnap, _ = loadEmbeddedSnapshots()
	})
	return cloneSnapshot(embeddedSnap)
}

// NewStore initializes a Store backed by embedded snapshots, optional stateDir
// disk cache, and optional GitHub remote cache URL.
func NewStore(stateDir, remoteURL string) *Store {
	base, overrides := loadEmbeddedSnapshots()
	s := &Store{
		stateDir:   strings.TrimSpace(stateDir),
		remoteURL:  strings.TrimSpace(remoteURL),
		httpClient: &http.Client{Timeout: 10 * time.Second},
		overrides:  overrides,
		snap:       base,
	}
	if s.stateDir != "" {
		s.loadDiskCacheLocked()
	}
	return s
}

func (s *Store) cachePath() string {
	if s == nil || s.stateDir == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(s.stateDir), cacheFileName)
}

func (s *Store) RemoteURL() string {
	if s == nil {
		return ""
	}
	return s.remoteURL
}

func (s *Store) Snapshot() Snapshot {
	if s == nil {
		return embeddedFallbackSnapshot()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneSnapshot(s.snap)
}

func (s *Store) Lookup(rawModel string) LookupResult {
	return LookupInSnapshot(s.Snapshot(), rawModel)
}

func (s *Store) loadDiskCacheLocked() {
	path := s.cachePath()
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var cached diskCachePayload
	if json.Unmarshal(raw, &cached) != nil || validateSnapshot(cached.Snapshot) != nil {
		return
	}
	merged := cached.Snapshot
	merged.Cards = mergeCards(cached.Snapshot.Cards, s.overrides)
	s.snap = merged
	s.etag = strings.TrimSpace(cached.ETag)
}

// Refresh fetches updated model cards from remoteURL with ETag revalidation.
// Any network or schema failure leaves the current in-memory snapshot intact.
func (s *Store) Refresh(ctx context.Context) (RefreshResult, error) {
	if s == nil {
		snap := embeddedFallbackSnapshot()
		return RefreshResult{Updated: false, Source: snap.Source, UpdatedAt: snap.UpdatedAt, Count: len(snap.Cards)}, nil
	}
	s.mu.RLock()
	remoteURL := s.remoteURL
	etag := s.etag
	current := s.snap
	s.mu.RUnlock()

	if remoteURL == "" || strings.EqualFold(remoteURL, "off") {
		return RefreshResult{
			Updated:   false,
			Source:    current.Source,
			UpdatedAt: current.UpdatedAt,
			Count:     len(current.Cards),
		}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, remoteURL, nil)
	if err != nil {
		return RefreshResult{}, err
	}
	req.Header.Set("User-Agent", "codex-remote-modelcard/1.0")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return RefreshResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return RefreshResult{
			Updated:   false,
			Source:    current.Source,
			UpdatedAt: current.UpdatedAt,
			Count:     len(current.Cards),
		}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return RefreshResult{}, fmt.Errorf("remote modelcards HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteBodyBytes))
	if err != nil {
		return RefreshResult{}, err
	}
	var fetched Snapshot
	if err := json.Unmarshal(body, &fetched); err != nil {
		return RefreshResult{}, fmt.Errorf("invalid modelcards json: %w", err)
	}
	if err := validateSnapshot(fetched); err != nil {
		return RefreshResult{}, err
	}

	nextETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if strings.TrimSpace(fetched.Source) == "" {
		fetched.Source = "remote-cache"
	} else if !strings.Contains(fetched.Source, "remote") {
		fetched.Source = "remote:" + fetched.Source
	}
	merged := cloneSnapshot(fetched)
	merged.Cards = mergeCards(fetched.Cards, s.overrides)

	if path := s.cachePath(); path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
			payload, mErr := json.MarshalIndent(diskCachePayload{
				ETag:      nextETag,
				FetchedAt: time.Now().UTC().Format(time.RFC3339),
				Snapshot:  merged,
			}, "", "  ")
			if mErr == nil {
				_ = atomicfile.Write(path, payload, 0o600)
			}
		}
	}

	s.mu.Lock()
	s.snap = merged
	if nextETag != "" {
		s.etag = nextETag
	}
	s.mu.Unlock()

	return RefreshResult{
		Updated:   true,
		Source:    merged.Source,
		UpdatedAt: merged.UpdatedAt,
		Count:     len(merged.Cards),
	}, nil
}

func validateSnapshot(snap Snapshot) error {
	if snap.SchemaVersion != 1 {
		return fmt.Errorf("unsupported modelcards schemaVersion %d", snap.SchemaVersion)
	}
	if len(snap.Cards) == 0 {
		return fmt.Errorf("modelcards snapshot has zero cards")
	}
	for _, card := range snap.Cards {
		if strings.TrimSpace(card.ID) == "" || card.ContextWindow <= 0 {
			return fmt.Errorf("invalid model card entry %q", card.ID)
		}
	}
	return nil
}

func mergeCards(base, overrides []Card) []Card {
	overrideIDs := make(map[string]bool, len(overrides))
	out := make([]Card, 0, len(overrides)+len(base))
	for _, card := range overrides {
		id := strings.ToLower(strings.TrimSpace(card.ID))
		if id == "" {
			continue
		}
		overrideIDs[id] = true
		out = append(out, cloneCard(card))
	}
	for _, card := range base {
		id := strings.ToLower(strings.TrimSpace(card.ID))
		if id == "" || overrideIDs[id] {
			continue
		}
		out = append(out, cloneCard(card))
	}
	return out
}

func cloneSnapshot(snap Snapshot) Snapshot {
	out := snap
	out.Cards = make([]Card, len(snap.Cards))
	for i, c := range snap.Cards {
		out.Cards[i] = cloneCard(c)
	}
	return out
}
