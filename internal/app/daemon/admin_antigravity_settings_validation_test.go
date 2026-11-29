package daemon

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func TestAdminAntigravitySettingsValidatesExplicitBinaryPath(t *testing.T) {
	tmpDir := t.TempDir()
	selfBin := filepath.Join(tmpDir, "bin", executableName("codex-remote"))
	writeExecutableFile(t, selfBin, "self")
	validAgy := filepath.Join(tmpDir, "bin", executableName("agy"))
	writeExecutableFile(t, validAgy, "agy")

	app, configPath := newFeishuAdminTestApp(t, config.DefaultAppConfig(), defaultFeishuServices(), &fakeAdminGatewayController{}, false, "")
	app.SetHeadlessRuntime(HeadlessRuntimeConfig{
		BinaryPath: selfBin,
		Paths:      relayruntime.Paths{StateDir: tmpDir, LogsDir: tmpDir},
		BaseEnv:    []string{"PATH=" + filepath.Dir(validAgy)},
	})

	cases := []struct {
		name     string
		body     string
		wantCode string
	}{
		{
			name:     "relative path",
			body:     `{"binaryPath":"bin/agy"}`,
			wantCode: "binary_path_relative",
		},
		{
			name:     "self loop",
			body:     fmt.Sprintf(`{"binaryPath":%q}`, selfBin),
			wantCode: "binary_path_self_loop",
		},
		{
			name:     "missing binary",
			body:     fmt.Sprintf(`{"binaryPath":%q}`, filepath.Join(tmpDir, "missing", executableName("agy"))),
			wantCode: "binary_path_invalid",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/settings", tc.body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("PUT %s status=%d body=%s, want 400 %s", tc.body, rec.Code, rec.Body.String(), tc.wantCode)
			}
		})
	}

	// Partial PUT without binaryPath succeeds even before valid binaryPath is saved.
	partialRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/settings", `{"promptInjectionMode":"append"}`)
	if partialRec.Code != http.StatusOK {
		t.Fatalf("partial PUT status=%d body=%s", partialRec.Code, partialRec.Body.String())
	}

	okRec := performAdminRequest(t, app, http.MethodPut, "/api/admin/antigravity/settings", fmt.Sprintf(`{"binaryPath":%q}`, `"`+validAgy+`"`))
	if okRec.Code != http.StatusOK {
		t.Fatalf("valid PUT status=%d body=%s", okRec.Code, okRec.Body.String())
	}
	loaded, err := config.LoadAppConfigAtPath(configPath)
	if err != nil {
		t.Fatalf("LoadAppConfigAtPath: %v", err)
	}
	if loaded.Config.Antigravity.BinaryPath != validAgy {
		t.Fatalf("saved binaryPath = %q, want %q", loaded.Config.Antigravity.BinaryPath, validAgy)
	}
}
