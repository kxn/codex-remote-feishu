package team

import (
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestSupportsLiveTurnSteerIncludesAntigravity(t *testing.T) {
	for _, tc := range []struct {
		backend agentproto.Backend
		want    bool
	}{
		{agentproto.BackendCodex, true},
		{agentproto.BackendClaude, true},
		{agentproto.BackendAntigravity, true},
		{agentproto.BackendOpenCode, false},
	} {
		if got := SupportsLiveTurnSteer(tc.backend); got != tc.want {
			t.Fatalf("SupportsLiveTurnSteer(%q) = %v, want %v", tc.backend, got, tc.want)
		}
	}
}

func TestIsFatalBootErrorRecognizesAntigravityFailures(t *testing.T) {
	for _, msg := range []string{
		"antigravity_binary_not_found",
		"antigravity (agy) executable not found",
		"antigravity_model_unavailable: unknown model",
		"antigravity_auth_required",
	} {
		if !IsFatalBootError(msg) {
			t.Fatalf("expected IsFatalBootError(%q) = true", msg)
		}
	}
}
