package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAdminAntigravityModelsEndpointCachesAndFallsBackGracefully(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	agyPath := filepath.Join(home, executableName("agy"))
	writeExecutableFile(t, agyPath, "fake-agy")

	app, _, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)

	withRuntimeRequirementsAntigravityResolver(t, func(env []string, configured string) (string, error) {
		_, _ = env, configured
		return "", errors.New("agy missing")
	})

	recMissing := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/models", "")
	if recMissing.Code != http.StatusOK {
		t.Fatalf("missing binary status = %d, want 200", recMissing.Code)
	}
	var missingPayload antigravityModelsResponse
	if err := json.NewDecoder(recMissing.Body).Decode(&missingPayload); err != nil {
		t.Fatalf("decode missing payload: %v", err)
	}
	if missingPayload.Available || len(missingPayload.Models) != 0 || missingPayload.Error == "" {
		t.Fatalf("unexpected missing payload: %#v", missingPayload)
	}

	probeCalls := 0
	withRuntimeRequirementsAntigravityResolver(t, func(env []string, configured string) (string, error) {
		_, _ = env, configured
		return agyPath, nil
	})
	app.admin.probeAntigravityModels = func(_ context.Context, bin string) (antigravityModelsResponse, error) {
		probeCalls++
		return antigravityModelsResponse{
			Available:    true,
			BinaryPath:   bin,
			DefaultModel: "gemini-4-neon",
			Models: []antigravityModelOption{
				{ID: "gemini-4-neon", Name: "Gemini 4 Neon", Efforts: []string{"low", "high"}},
				{ID: "claude-opus-5-5", Name: "Claude Opus 5.5"},
			},
		}, nil
	}

	for i := 0; i < 2; i++ {
		rec := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/models", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("call %d status = %d, want 200", i, rec.Code)
		}
		var payload antigravityModelsResponse
		if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if !payload.Available || payload.DefaultModel != "gemini-4-neon" || len(payload.Models) != 2 {
			t.Fatalf("unexpected payload: %#v", payload)
		}
	}
	if probeCalls != 1 {
		t.Fatalf("expected 60s cache to reuse probe result, got probeCalls=%d", probeCalls)
	}

	parsed := parseAntigravityModelsResult(agyPath, map[string]any{
		"models": map[string]any{
			"currentModelId": "gemini-4-neon",
			"availableModels": []any{
				map[string]any{"modelId": "gemini-4-neon", "name": "Gemini 4 Neon", "description": "Fast"},
				map[string]any{"modelId": "gemini-4-neon", "name": "Duplicate"},
				map[string]any{"id": "claude-opus-5-5", "name": "Claude Opus 5.5"},
			},
		},
		"configOptions": []any{
			map[string]any{
				"id":       "thought_level",
				"category": "thought_level",
				"options": []any{
					map[string]any{"value": "low"},
					map[string]any{"value": "high"},
				},
			},
		},
	})
	if !parsed.Available || parsed.DefaultModel != "gemini-4-neon" || len(parsed.Models) != 2 {
		t.Fatalf("parseAntigravityModelsResult = %#v", parsed)
	}
	if len(parsed.Models[0].Efforts) != 2 || parsed.Models[0].Efforts[1] != "high" {
		t.Fatalf("unexpected model efforts = %#v", parsed.Models[0].Efforts)
	}
	if len(parsed.Models[1].Efforts) != 0 {
		t.Fatalf("expected non-active model without variants to have empty efforts, got %#v", parsed.Models[1].Efforts)
	}

	probeEnv := antigravityModelsProbeEnv([]string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://proxy.internal:7890",
		"NO_PROXY=corp.local",
	})
	var gotProxy, gotNoProxy string
	for _, kv := range probeEnv {
		if strings.HasPrefix(kv, "HTTPS_PROXY=") {
			gotProxy = kv
		}
		if strings.HasPrefix(kv, "NO_PROXY=") {
			gotNoProxy = kv
		}
	}
	if gotProxy != "HTTPS_PROXY=http://proxy.internal:7890" {
		t.Fatalf("expected probe env to preserve HTTPS_PROXY, got %q", gotProxy)
	}
	if gotNoProxy != "NO_PROXY=corp.local,127.0.0.1,localhost" {
		t.Fatalf("expected merged NO_PROXY, got %q", gotNoProxy)
	}

	realStyle := parseAntigravityModelsResult(agyPath, map[string]any{
		"models": map[string]any{
			"currentModelId": "gemini-4-neon-high",
			"availableModels": []any{
				map[string]any{"modelId": "gemini-4-neon-low", "name": "Gemini 4 Neon (Low)"},
				map[string]any{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon (High)"},
				map[string]any{"modelId": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
			},
		},
		"configOptions": []any{
			map[string]any{
				"id":           "model",
				"category":     "model",
				"currentValue": "gemini-4-neon",
				"options": []any{
					map[string]any{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
					map[string]any{"value": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
				},
			},
			map[string]any{
				"id":       "thought_level",
				"category": "thought_level",
				"options": []any{
					map[string]any{"value": "low"},
					map[string]any{"value": "high"},
				},
			},
		},
	})
	if len(realStyle.Models) != 3 {
		t.Fatalf("realStyle len = %d, want 3", len(realStyle.Models))
	}
	if !reflect.DeepEqual(realStyle.Models[0].Efforts, []string{"low"}) ||
		!reflect.DeepEqual(realStyle.Models[1].Efforts, []string{"high"}) ||
		len(realStyle.Models[2].Efforts) != 0 {
		t.Fatalf("unexpected realStyle efforts: %#v", realStyle.Models)
	}

	fallback := parseAntigravityModelsResult(agyPath, map[string]any{
		"configOptions": []any{
			map[string]any{
				"id":           "model",
				"category":     "model",
				"currentValue": "gemini-3-flash",
				"options": []any{
					map[string]any{"value": "gemini-3-flash", "name": "Gemini 3 Flash"},
					map[string]any{"value": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
				},
			},
			map[string]any{
				"id":       "thought_level",
				"category": "thought_level",
				"options": []any{
					map[string]any{"value": "minimal"},
					map[string]any{"value": "low"},
				},
			},
		},
	})
	if fallback.DefaultModel != "gemini-3-flash" || len(fallback.Models) != 2 {
		t.Fatalf("fallback models = %#v", fallback)
	}
	if !reflect.DeepEqual(fallback.Models[0].Efforts, []string{"minimal", "low"}) || len(fallback.Models[1].Efforts) != 0 {
		t.Fatalf("unexpected fallback efforts: %#v", fallback.Models)
	}

	nested := parseAntigravityModelsResult(agyPath, map[string]any{
		"configOptions": []any{
			map[string]any{
				"id":           "model",
				"category":     "model",
				"currentValue": "gemini-4-neon",
				"options": []any{
					map[string]any{
						"label": "Google",
						"options": []any{
							map[string]any{"value": "gemini-4-neon", "name": "Gemini 4 Neon", "description": "Grouped"},
						},
					},
				},
			},
			map[string]any{
				"id":       "reasoning",
				"category": "thinking_level",
				"options": []any{
					map[string]any{
						"label": "Levels",
						"options": []any{
							map[string]any{"value": "HIGH"},
							map[string]any{"value": "unsupported"},
						},
					},
				},
			},
		},
	})
	if len(nested.Models) != 1 || nested.Models[0].ID != "gemini-4-neon" || nested.Models[0].Description != "Grouped" {
		t.Fatalf("unexpected nested catalog models: %#v", nested.Models)
	}
	if !reflect.DeepEqual(nested.Models[0].Efforts, []string{"high"}) {
		t.Fatalf("unexpected nested efforts = %#v, want [high]", nested.Models[0].Efforts)
	}
}

func TestAdminAntigravityModelsEndpointRefreshQueryBypassesCache(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	binaryPath := filepath.Join(home, executableName("codex-remote"))
	writeExecutableFile(t, binaryPath, "wrapper-binary")
	agyPath := filepath.Join(home, executableName("agy"))
	writeExecutableFile(t, agyPath, "fake-agy")

	app, _, _ := newVSCodeAdminTestApp(t, home, binaryPath, false)
	withRuntimeRequirementsAntigravityResolver(t, func(env []string, configured string) (string, error) {
		_, _ = env, configured
		return agyPath, nil
	})
	probeCalls := 0
	app.admin.probeAntigravityModels = func(_ context.Context, bin string) (antigravityModelsResponse, error) {
		probeCalls++
		if probeCalls == 1 {
			return antigravityModelsResponse{
				Available:    true,
				BinaryPath:   bin,
				DefaultModel: "gemini-4-neon",
				Models: []antigravityModelOption{
					{ID: "gemini-4-neon", Name: "Gemini 4 Neon"},
				},
			}, nil
		}
		return antigravityModelsResponse{
			Available:    true,
			BinaryPath:   bin,
			DefaultModel: "gemini-4-ultra",
			Models: []antigravityModelOption{
				{ID: "gemini-4-neon", Name: "Gemini 4 Neon"},
				{ID: "gemini-4-ultra", Name: "Gemini 4 Ultra"},
			},
		}, nil
	}

	first := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/models", "")
	second := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/models", "")
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("expected 200 on initial/cached requests, got %d / %d", first.Code, second.Code)
	}
	if probeCalls != 1 {
		t.Fatalf("expected second normal request to use cache (probeCalls=1), got %d", probeCalls)
	}

	refreshed := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/models?refresh=1", "")
	if refreshed.Code != http.StatusOK {
		t.Fatalf("refresh request status = %d, want 200", refreshed.Code)
	}
	if probeCalls != 2 {
		t.Fatalf("expected ?refresh=1 to bypass cache and re-probe (probeCalls=2), got %d", probeCalls)
	}
	var payload antigravityModelsResponse
	if err := json.NewDecoder(refreshed.Body).Decode(&payload); err != nil {
		t.Fatalf("decode refreshed payload: %v", err)
	}
	if payload.DefaultModel != "gemini-4-ultra" || len(payload.Models) != 2 {
		t.Fatalf("expected refreshed models payload, got %#v", payload)
	}
}

func TestAdminAntigravityInvalidationFencesRunningProbe(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	bin := filepath.Join(home, executableName("agy"))
	writeExecutableFile(t, bin, "fake-agy")
	app, _, _ := newVSCodeAdminTestApp(t, home, bin, false)
	withRuntimeRequirementsAntigravityResolver(t, func([]string, string) (string, error) { return bin, nil })
	calls := 0
	app.admin.probeAntigravityModels = func(context.Context, string) (antigravityModelsResponse, error) {
		calls++
		if calls == 1 {
			app.antigravityModels.invalidate()
		}
		return antigravityModelsResponse{Available: true}, nil
	}
	for range 3 {
		resp := performAdminRequest(t, app, http.MethodGet, "/api/admin/antigravity/models", "")
		if resp.Code != http.StatusOK {
			t.Fatal(resp.Code)
		}
	}
	if calls != 2 {
		t.Fatalf("probes=%d, want invalidated probe, fresh probe and cache hit", calls)
	}
}
