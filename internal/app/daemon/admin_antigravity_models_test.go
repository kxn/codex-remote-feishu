package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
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
}
