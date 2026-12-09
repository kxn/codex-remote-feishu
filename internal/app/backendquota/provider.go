package backendquota

import (
	"context"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

// RefreshMode describes how a backend supplies official subscription quota.
type RefreshMode string

const (
	RefreshModeUnsupported      RefreshMode = "unsupported"
	RefreshModePassiveOnly      RefreshMode = "passive_only"
	RefreshModeActiveAndPassive RefreshMode = "active_and_passive"
	RefreshModeActiveOnly       RefreshMode = "active_only"
)

// SupportsActive reports whether the refresh mode supports active background polling.
func (m RefreshMode) SupportsActive() bool {
	return m == RefreshModeActiveAndPassive || m == RefreshModeActiveOnly
}

// Target identifies which backend/profile quota cache bucket is being queried or updated.
type Target struct {
	Backend    agentproto.Backend
	ProfileID  string
	InstanceID string
}

// CodexLaunchSpec carries the resolved Codex app-server launch material for active quota probing.
type CodexLaunchSpec struct {
	Eligible   bool
	Kind       state.CodexProfileKind
	BinaryPath string
	Env        []string
	Args       []string
}

// ProbeContext supplies in-memory eligibility hints and lazy launch resolvers for background probes.
type ProbeContext struct {
	ActiveRefreshDisabled    bool
	CodexProfileKind         state.CodexProfileKind
	ClaudeOfficialEligible   bool
	CodexVersion             string
	ResolveCodexLaunch       func(ctx context.Context, profileID string) (CodexLaunchSpec, error)
	ResolveAntigravityLaunch func(ctx context.Context) (binaryPath string, env []string, ok bool)
}

// Provider encapsulates backend-specific official subscription quota caching and probing.
type Provider interface {
	Backend() agentproto.Backend
	RefreshMode() RefreshMode
	CacheKey(target Target, pctx ProbeContext) string
	Fetch(ctx context.Context, target Target, pctx ProbeContext) (*agentproto.AccountQuotaSnapshot, error)
}

// DefaultProviders returns the built-in quota providers for supported backends.
func DefaultProviders() []Provider {
	return []Provider{
		NewCodexProvider(),
		NewAntigravityProvider(),
		NewClaudeProvider(),
	}
}
