package backendquota

import (
	"context"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type claudeQuotaProvider struct{}

// NewClaudeProvider constructs the Claude passive-only official subscription quota provider.
func NewClaudeProvider() Provider {
	return claudeQuotaProvider{}
}

func (claudeQuotaProvider) Backend() agentproto.Backend {
	return agentproto.BackendClaude
}

func (claudeQuotaProvider) RefreshMode() RefreshMode {
	return RefreshModePassiveOnly
}

func (claudeQuotaProvider) CacheKey(_ Target, pctx ProbeContext) string {
	if !pctx.ClaudeOfficialEligible {
		return ""
	}
	return "claude:official"
}

func (claudeQuotaProvider) Fetch(context.Context, Target, ProbeContext) (*agentproto.AccountQuotaSnapshot, error) {
	return nil, nil
}
