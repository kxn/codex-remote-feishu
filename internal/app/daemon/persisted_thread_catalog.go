package daemon

import (
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/antigravitystate"
	"github.com/kxn/codex-remote-feishu/internal/claudestate"
	"github.com/kxn/codex-remote-feishu/internal/codexdaemon"
	"github.com/kxn/codex-remote-feishu/internal/codexstate"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	"github.com/kxn/codex-remote-feishu/internal/core/threadcatalogcontract"
	"github.com/kxn/codex-remote-feishu/internal/deepseekstate"
	"github.com/kxn/codex-remote-feishu/internal/opencodestate"
)

type daemonPersistedThreadCatalog struct {
	mu          sync.RWMutex
	codex       *codexstate.SQLiteThreadCatalog
	codexLive   *codexdaemon.LiveCatalog
	claude      *claudestate.SessionCatalog
	opencode    *opencodestate.SQLiteThreadCatalog
	antigravity *antigravitystate.SQLiteThreadCatalog
	deepseek    *deepseekstate.ThreadCatalog
}

func (c *daemonPersistedThreadCatalog) RefreshDeepSeek(configuredHomeDir string, logf func(string, ...any)) {
	if c == nil {
		return
	}
	catalog := deepseekstate.NewDefaultThreadCatalog(configuredHomeDir, deepseekstate.CatalogOptions{Logf: logf})
	c.mu.Lock()
	c.deepseek = catalog
	c.mu.Unlock()
}

func (c *daemonPersistedThreadCatalog) deepSeekCatalog() *deepseekstate.ThreadCatalog {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	catalog := c.deepseek
	c.mu.RUnlock()
	return catalog
}

func (c *daemonPersistedThreadCatalog) RefreshAntigravity(antigravityStateDBPath string, logf func(string, ...any)) error {
	if c == nil {
		return nil
	}
	catalog, err := antigravitystate.NewDefaultSQLiteThreadCatalog(antigravityStateDBPath, antigravitystate.SQLiteThreadCatalogOptions{Logf: logf})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.antigravity = catalog
	c.mu.Unlock()
	return nil
}

func (c *daemonPersistedThreadCatalog) antigravityCatalog() *antigravitystate.SQLiteThreadCatalog {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	catalog := c.antigravity
	c.mu.RUnlock()
	return catalog
}

var _ threadcatalogcontract.BackendAwarePersistedThreadCatalog = (*daemonPersistedThreadCatalog)(nil)

func (a *App) SetPersistedThreadCatalog(catalog *daemonPersistedThreadCatalog) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.persistedCatalog = catalog
	if a.service != nil {
		if catalog != nil {
			a.service.SetPersistedThreadCatalog(catalog)
		} else {
			a.service.SetPersistedThreadCatalog(nil)
		}
	}
	a.mu.Unlock()
}

func (a *App) refreshAntigravityPersistedCatalog(stateDBPath string, logf func(string, ...any)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	catalog := a.persistedCatalog
	a.mu.Unlock()
	if catalog == nil {
		return
	}
	if err := catalog.RefreshAntigravity(stateDBPath, logf); err != nil && logf != nil {
		logf("refresh antigravity persisted catalog failed: %v", err)
	}
}

func (a *App) refreshDeepSeekPersistedCatalog(configuredHomeDir string, logf func(string, ...any)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	catalog := a.persistedCatalog
	a.mu.Unlock()
	if catalog == nil {
		return
	}
	catalog.RefreshDeepSeek(configuredHomeDir, logf)
}

func newDaemonPersistedThreadCatalog(antigravityStateDBPath string, logf func(string, ...any)) (*daemonPersistedThreadCatalog, error) {
	codexCatalog, err := codexstate.NewDefaultSQLiteThreadCatalog(codexstate.SQLiteThreadCatalogOptions{Logf: logf})
	if err != nil {
		return nil, err
	}
	opencodeCatalog, err := opencodestate.NewDefaultSQLiteThreadCatalog(opencodestate.SQLiteThreadCatalogOptions{Logf: logf})
	if err != nil {
		return nil, err
	}
	antigravityCatalog, err := antigravitystate.NewDefaultSQLiteThreadCatalog(antigravityStateDBPath, antigravitystate.SQLiteThreadCatalogOptions{Logf: logf})
	if err != nil {
		return nil, err
	}
	codexLive := codexdaemon.NewLiveCatalog(func() (string, []string) {
		loaded, loadErr := config.LoadAppConfig()
		baseEnv := config.EnsureLoopbackNoProxy(config.SupplementDetachedPATH(nil))
		configured := ""
		if loadErr == nil {
			configured = loaded.Config.Wrapper.CodexRealBinary
		}
		if resolved, resErr := config.ResolveCodexBinaryWithStaleFallback(baseEnv, configured, nil); resErr == nil && resolved.Path != "" {
			return resolved.Path, baseEnv
		}
		return configured, baseEnv
	}, codexCatalog, logf)
	return &daemonPersistedThreadCatalog{
		codex:       codexCatalog,
		codexLive:   codexLive,
		claude:      claudestate.NewSessionCatalog(claudestate.SessionCatalogOptions{Logf: logf}),
		opencode:    opencodeCatalog,
		antigravity: antigravityCatalog,
		deepseek:    deepseekstate.NewDefaultThreadCatalog("", deepseekstate.CatalogOptions{Logf: logf}),
	}, nil
}

func (c *daemonPersistedThreadCatalog) RecentThreads(limit int) ([]state.ThreadRecord, error) {
	return c.RecentThreadsForBackend(agentproto.BackendCodex, limit)
}

func (c *daemonPersistedThreadCatalog) RecentWorkspaces(limit int) (map[string]time.Time, error) {
	return c.RecentWorkspacesForBackend(agentproto.BackendCodex, limit)
}

func (c *daemonPersistedThreadCatalog) ThreadByID(threadID string) (*state.ThreadRecord, error) {
	return c.ThreadByIDForBackend(agentproto.BackendCodex, threadID)
}

func (c *daemonPersistedThreadCatalog) ExplicitThreadNames(threadIDs []string) (map[string]string, error) {
	if c == nil || c.codex == nil {
		return nil, nil
	}
	return c.codex.ExplicitThreadNames(threadIDs)
}

func (c *daemonPersistedThreadCatalog) catalogForBackend(backend agentproto.Backend) threadcatalogcontract.PersistedThreadCatalog {
	if c == nil {
		return nil
	}
	switch agentproto.NormalizeBackend(backend) {
	case agentproto.BackendCodexLive:
		if c.codexLive != nil {
			return c.codexLive
		}
		if c.codex != nil {
			return c.codex
		}
		return nil
	case agentproto.BackendClaude:
		if c.claude == nil {
			return nil
		}
		return c.claude
	case agentproto.BackendOpenCode:
		if c.opencode == nil {
			return nil
		}
		return c.opencode
	case agentproto.BackendAntigravity:
		if antigravity := c.antigravityCatalog(); antigravity != nil {
			return antigravity
		}
		return nil
	case agentproto.BackendDeepSeek:
		if ds := c.deepSeekCatalog(); ds != nil {
			return ds
		}
		return nil
	default:
		if c.codex == nil {
			return nil
		}
		return c.codex
	}
}

func (c *daemonPersistedThreadCatalog) RecentThreadsForBackend(backend agentproto.Backend, limit int) ([]state.ThreadRecord, error) {
	catalog := c.catalogForBackend(backend)
	if catalog == nil {
		return nil, nil
	}
	return catalog.RecentThreads(limit)
}

func (c *daemonPersistedThreadCatalog) RecentWorkspacesForBackend(backend agentproto.Backend, limit int) (map[string]time.Time, error) {
	catalog := c.catalogForBackend(backend)
	if catalog == nil {
		return nil, nil
	}
	return catalog.RecentWorkspaces(limit)
}

func (c *daemonPersistedThreadCatalog) ThreadByIDForBackend(backend agentproto.Backend, threadID string) (*state.ThreadRecord, error) {
	catalog := c.catalogForBackend(backend)
	if catalog == nil {
		return nil, nil
	}
	return catalog.ThreadByID(threadID)
}
