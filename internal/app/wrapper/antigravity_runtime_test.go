package wrapper

import (
	"bytes"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func normalizedTestTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return dir
}

func TestNewBackendRuntimeBuildsAntigravityWithTranslatorOptions(t *testing.T) {
	wsDir := normalizedTestTempDir(t)
	rt := newBackendRuntime(Config{
		Backend:                      agentproto.BackendAntigravity,
		InstanceID:                   "inst-agy-1",
		WorkspaceRoot:                wsDir,
		AntigravityRuntimeAccessMode: agentproto.AccessModeAcceptEdits,
		AntigravityModel:             "gemini-4-neon",
		AntigravityEffort:            "high",
		AntigravityAppendPrompt:      "follow team protocol",
	})
	agyRt, ok := rt.(*antigravityBackendRuntime)
	if !ok {
		t.Fatalf("runtime = %T, want *antigravityBackendRuntime", rt)
	}
	if agyRt.Backend() != agentproto.BackendAntigravity {
		t.Fatalf("Backend() = %q", agyRt.Backend())
	}
	caps := agyRt.Capabilities()
	if !caps.TurnSteer || !caps.ModelCatalog || !caps.SessionCatalog {
		t.Fatalf("unexpected antigravity capabilities: %#v", caps)
	}

	hello := New(Config{
		InstanceID:                   "inst-agy-1",
		Backend:                      agentproto.BackendAntigravity,
		WorkspaceRoot:                wsDir,
		AntigravityRuntimeAccessMode: agentproto.AccessModeAuto,
	}).relayHello()
	if hello.Instance.AntigravityRuntimeAccessMode != agentproto.AccessModeAuto {
		t.Fatalf("relayHello AntigravityRuntimeAccessMode = %q", hello.Instance.AntigravityRuntimeAccessMode)
	}
}

func TestAntigravityChildArgsAndLoopbackNoProxy(t *testing.T) {
	confirmArgs := antigravityChildArgs([]string{"antigravity-acp", "--dangerously-skip-permissions", "--verbose"}, agentproto.AccessModeConfirm)
	wantConfirm := []string{"acp", "--process-per-session", "--disable-telemetry", "--verbose"}
	if !slices.Equal(confirmArgs, wantConfirm) {
		t.Fatalf("confirm args = %#v, want %#v", confirmArgs, wantConfirm)
	}

	fullArgs := antigravityChildArgs([]string{"--cd=/tmp/work", "antigravity-acp", "acp"}, agentproto.AccessModeFullAccess)
	wantFull := []string{"acp", "--process-per-session", "--disable-telemetry", "--dangerously-skip-permissions"}
	if !slices.Equal(fullArgs, wantFull) {
		t.Fatalf("full args = %#v, want %#v", fullArgs, wantFull)
	}

	t.Setenv("HTTPS_PROXY", "http://host-proxy.invalid:8080")
	t.Setenv("NO_PROXY", "internal.corp")
	app := &App{
		config: Config{
			Args:                         []string{"antigravity-acp"},
			AntigravityRuntimeAccessMode: agentproto.AccessModeAuto,
			ChildProxyEnv:                []string{"HTTPS_PROXY=http://child-proxy.invalid:8443"},
		},
	}
	args, env := app.buildAntigravityChildLaunch()
	if !slices.Equal(args, []string{"acp", "--process-per-session", "--disable-telemetry"}) {
		t.Fatalf("buildAntigravityChildLaunch args = %#v", args)
	}
	var gotProxy, gotNoProxy, gotLowerNoProxy string
	for _, kv := range env {
		switch {
		case strings.HasPrefix(kv, "HTTPS_PROXY="):
			gotProxy = kv
		case strings.HasPrefix(kv, "NO_PROXY="):
			gotNoProxy = kv
		case strings.HasPrefix(kv, "no_proxy="):
			gotLowerNoProxy = kv
		}
	}
	if gotProxy != "HTTPS_PROXY=http://child-proxy.invalid:8443" {
		t.Fatalf("proxy env = %q", gotProxy)
	}
	if !strings.Contains(gotNoProxy, "internal.corp") || !strings.Contains(gotNoProxy, "127.0.0.1") || !strings.Contains(gotNoProxy, "localhost") {
		t.Fatalf("NO_PROXY = %q", gotNoProxy)
	}
	if !strings.Contains(gotLowerNoProxy, "127.0.0.1") || !strings.Contains(gotLowerNoProxy, "localhost") {
		t.Fatalf("no_proxy = %q", gotLowerNoProxy)
	}
}

func TestBootstrapACPChildAntigravity(t *testing.T) {
	translator := acpadapter.NewTranslatorWithOptions("inst-1", t.TempDir(), acpadapter.TranslatorOptions{
		Dialect: acpadapter.DialectAntigravity,
	})
	app := &App{runtime: &antigravityBackendRuntime{opencodeBackendRuntime: &opencodeBackendRuntime{translator: translator}}}
	var childStdin bytes.Buffer
	respLine := `{"jsonrpc":"2.0","id":"relay-initialize-1","result":{"protocolVersion":1,"agentCapabilities":{"loadSession":false,"mcpCapabilities":{"http":true},"sessionCapabilities":{"resume":{},"list":{},"close":{}},"_meta":{"antigravity":{"systemPrompt":{"append":true}}}}}}` + "\n"
	reader, err := app.bootstrapACPChild("antigravity", translator, &childStdin, strings.NewReader(respLine), nil, nil)
	if err != nil {
		t.Fatalf("bootstrapACPChild: %v", err)
	}
	rest, _ := io.ReadAll(reader)
	if len(rest) != 0 {
		t.Fatalf("unexpected trailing bytes: %q", string(rest))
	}
	if !strings.Contains(childStdin.String(), `"initialize"`) {
		t.Fatalf("expected initialize frame written to childStdin, got %q", childStdin.String())
	}
}
