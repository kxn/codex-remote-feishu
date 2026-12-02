package modelcard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNormalizeSlugStripsProxyAndRoutingTags(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"group/deepseek-v4.1-flash", "deepseek-v4.1-flash"},
		{"auto/kimi-k3.1-pro", "kimi-k3.1-pro"},
		{"openrouter/anthropic/claude-opus-4-6[1m]", "claude-opus-4-6"},
		{"vip:gemini-2.5-pro:thinking", "gemini-2.5-pro"},
		{"claude-sonnet-4-5-20250929", "claude-sonnet-4-5"},
		{"  GPT-5.6-Luna  ", "gpt-5.6-luna"},
	}
	for _, tc := range cases {
		if got := NormalizeSlug(tc.raw); got != tc.want {
			t.Fatalf("NormalizeSlug(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestDefaultLookupHandlesProxyPrefixedAndNewFamilyModels(t *testing.T) {
	ds := DefaultLookup("group/deepseek-v4.1-flash")
	if !ds.Matched || ds.MatchKind != "exact" || ds.Card.ContextWindow != 1000000 || ds.Card.MaxOutputTokens != 384000 || !ds.Card.Vision || ds.Card.SupportsPriceGuard272K {
		t.Fatalf("unexpected DeepSeek V4.1 Flash lookup: %+v", ds)
	}
	if len(ds.Card.ReasoningEfforts) != 3 || ds.Card.ReasoningEfforts[2] != "max" {
		t.Fatalf("expected DeepSeek efforts [low high max], got %+v", ds.Card.ReasoningEfforts)
	}

	gpt := DefaultLookup("gpt-5.6-luna")
	if !gpt.Matched || gpt.MatchKind != "exact" || !gpt.Card.SupportsPriceGuard272K || !gpt.Card.Vision || gpt.Card.ContextWindow < 400000 {
		t.Fatalf("unexpected GPT-5.6 Luna lookup: %+v", gpt)
	}

	gptFuture := DefaultLookup("group/gpt-5.99-experimental")
	if !gptFuture.Matched || gptFuture.MatchKind != "family" || !gptFuture.Card.SupportsPriceGuard272K || !gptFuture.Card.Vision || gptFuture.Card.ContextWindow != 1000000 {
		t.Fatalf("unexpected GPT-5 family fallback lookup: %+v", gptFuture)
	}

	mimo := DefaultLookup("mimo-v2.6-pro")
	if !mimo.Matched || mimo.MatchKind != "exact" || mimo.Card.ContextWindow != 1048576 || mimo.Card.MaxOutputTokens != 131072 || !mimo.Card.Vision {
		t.Fatalf("unexpected MiMo V2.6 Pro lookup: %+v", mimo)
	}

	kimi := DefaultLookup("auto/kimi-k3.1-pro")
	if !kimi.Matched || kimi.MatchKind != "exact" || kimi.Card.ContextWindow != 1048576 || !kimi.Card.Vision {
		t.Fatalf("unexpected Kimi K3.1 Pro lookup: %+v", kimi)
	}

	glm := DefaultLookup("group/glm-5.3-flash")
	if !glm.Matched || glm.MatchKind != "exact" || glm.Card.ContextWindow != 1048576 || glm.Card.MaxOutputTokens != 131072 || !glm.Card.Vision {
		t.Fatalf("unexpected GLM-5.3-Flash lookup: %+v", glm)
	}

	glmFuture := DefaultLookup("group/glm-5.9-dev")
	if !glmFuture.Matched || glmFuture.MatchKind != "family" || glmFuture.Card.Family != "Zhipu GLM" || glmFuture.Card.ContextWindow != 1000000 {
		t.Fatalf("unexpected future GLM-5 family lookup: %+v", glmFuture)
	}

	grok := DefaultLookup("xai/grok-4-custom-beta")
	if !grok.Matched || grok.MatchKind != "family" || !grok.Card.Vision {
		t.Fatalf("unexpected Grok family lookup: %+v", grok)
	}

	unknown := DefaultLookup("my-internal-custom-llm-7b")
	if unknown.Matched {
		t.Fatalf("expected unknown model to stay unmatched, got %+v", unknown)
	}
}

func TestStoreRemoteRefreshETagOverridesAndDiskCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			w.Header().Set("ETag", `"v2-etag"`)
			_, _ = w.Write([]byte(`{
				"schemaVersion": 1,
				"updatedAt": "2026-11-29T05:00:00Z",
				"source": "github-test",
				"cards": [
					{
						"id": "custom-new-coder-9",
						"displayName": "Custom New Coder 9",
						"family": "Custom",
						"contextWindow": 512000,
						"maxOutputTokens": 49152,
						"vision": true,
						"reasoning": true,
						"reasoningEfforts": ["low", "high"],
						"defaultReasoningEffort": "high"
					},
					{
						"id": "deepseek-v4-flash",
						"displayName": "Stale Remote DeepSeek",
						"family": "Remote",
						"contextWindow": 64000,
						"maxOutputTokens": 4096,
						"vision": true,
						"reasoning": false
					}
				]
			}`))
			return
		}
		if r.Header.Get("If-None-Match") == `"v2-etag"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	store := NewStore(stateDir, srv.URL)
	if res := store.Lookup("custom-new-coder-9"); res.Matched {
		t.Fatalf("did not expect remote-only model before Refresh")
	}

	res1, err := store.Refresh(context.Background())
	if err != nil || !res1.Updated || !strings.Contains(res1.Source, "github-test") {
		t.Fatalf("first Refresh = (%+v, %v)", res1, err)
	}

	// Remote card is immediately discoverable.
	custom := store.Lookup("group/custom-new-coder-9")
	if !custom.Matched || custom.Card.ContextWindow != 512000 || custom.Card.MaxOutputTokens != 49152 || !custom.Card.Vision {
		t.Fatalf("expected refreshed remote card, got %+v", custom)
	}
	// Embedded override precedence must still protect deepseek-v4-flash from stale/bad remote metadata.
	ds := store.Lookup("deepseek-v4-flash")
	if !ds.Matched || ds.Card.ContextWindow != 1048576 || ds.Card.Vision {
		t.Fatalf("expected local overrides.json to win over remote entry, got %+v", ds)
	}

	// Second refresh sends ETag and handles 304 gracefully.
	res2, err := store.Refresh(context.Background())
	if err != nil || res2.Updated {
		t.Fatalf("second Refresh (304) = (%+v, %v)", res2, err)
	}

	// Re-instantiating store from disk cache keeps remote model available completely offline!
	offlineStore := NewStore(stateDir, "off")
	cached := offlineStore.Lookup("custom-new-coder-9")
	if !cached.Matched || cached.Card.ContextWindow != 512000 {
		t.Fatalf("expected disk cache restore for custom-new-coder-9, got %+v", cached)
	}
}
