package wrapper

import (
	"bytes"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/config"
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
	if _, err := agyRt.translator.BuildInitializeFrame(); err != nil {
		t.Fatalf("BuildInitializeFrame: %v", err)
	}
	defaultPromptRes, err := agyRt.translator.TranslateCommand(agentproto.Command{
		CommandID: "cmd-rule-default",
		Kind:      agentproto.CommandPromptSend,
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
	})
	if err != nil {
		t.Fatalf("default rule_file TranslateCommand: %v", err)
	}
	if strings.Contains(string(defaultPromptRes.OutboundToChild[0]), "systemPrompt") {
		t.Fatalf("default rule_file wrapper runtime must not emit systemPrompt metadata: %s", string(defaultPromptRes.OutboundToChild[0]))
	}
	rtAppend := newBackendRuntime(Config{
		Backend:                        agentproto.BackendAntigravity,
		InstanceID:                     "inst-agy-2",
		WorkspaceRoot:                  wsDir,
		AntigravityPromptInjectionMode: config.AntigravityPromptInjectionAppend,
		AntigravityAppendPrompt:        "follow team protocol",
	}).(*antigravityBackendRuntime)
	appendRes, err := rtAppend.translator.TranslateCommand(agentproto.Command{
		CommandID: "cmd-append",
		Kind:      agentproto.CommandPromptSend,
		Prompt:    agentproto.Prompt{Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "hi"}}},
	})
	if err != nil {
		t.Fatalf("append TranslateCommand: %v", err)
	}
	if !strings.Contains(string(appendRes.OutboundToChild[0]), "follow team protocol") {
		t.Fatalf("append runtime missing systemPrompt append: %s", string(appendRes.OutboundToChild[0]))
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
	confirmArgs := antigravityChildArgs([]string{"antigravity-acp", "--dangerously-skip-permissions", "--verbose"}, agentproto.AccessModeConfirm, "")
	wantConfirm := []string{"acp", "--process-per-session", "--disable-telemetry", "--verbose"}
	if !slices.Equal(confirmArgs, wantConfirm) {
		t.Fatalf("confirm args = %#v, want %#v", confirmArgs, wantConfirm)
	}

	fullArgs := antigravityChildArgs([]string{"--cd=/tmp/work", "antigravity-acp", "acp"}, agentproto.AccessModeFullAccess, "/tmp/agy-rules")
	wantFull := []string{"acp", "--process-per-session", "--disable-telemetry", "--dangerously-skip-permissions", "--add-dir", "/tmp/agy-rules"}
	if !slices.Equal(fullArgs, wantFull) {
		t.Fatalf("full args = %#v, want %#v", fullArgs, wantFull)
	}

	dedupArgs := antigravityChildArgs([]string{"antigravity-acp", "--add-dir", "/tmp/agy-rules"}, agentproto.AccessModeConfirm, "/tmp/agy-rules")
	wantDedup := []string{"acp", "--process-per-session", "--disable-telemetry", "--add-dir", "/tmp/agy-rules"}
	if !slices.Equal(dedupArgs, wantDedup) {
		t.Fatalf("dedup args = %#v, want %#v", dedupArgs, wantDedup)
	}

	t.Setenv("HTTPS_PROXY", "http://host-proxy.invalid:8080")
	t.Setenv("NO_PROXY", "internal.corp")
	app := &App{
		config: Config{
			Args:                         []string{"antigravity-acp"},
			AntigravityRuntimeAccessMode: agentproto.AccessModeAuto,
			AntigravityRuleDir:           "/tmp/agy-rules",
			ChildProxyEnv:                []string{"HTTPS_PROXY=http://child-proxy.invalid:8443"},
		},
	}
	args, env := app.buildAntigravityChildLaunch()
	if !slices.Equal(args, []string{"acp", "--process-per-session", "--disable-telemetry", "--add-dir", "/tmp/agy-rules"}) {
		t.Fatalf("rule_file default buildAntigravityChildLaunch args = %#v", args)
	}

	appAppend := &App{
		config: Config{
			Args:                           []string{"antigravity-acp"},
			AntigravityRuntimeAccessMode:   agentproto.AccessModeAuto,
			AntigravityPromptInjectionMode: config.AntigravityPromptInjectionAppend,
			AntigravityRuleDir:             "/tmp/agy-rules",
		},
	}
	appendArgs, _ := appAppend.buildAntigravityChildLaunch()
	if !slices.Equal(appendArgs, []string{"acp", "--process-per-session", "--disable-telemetry"}) {
		t.Fatalf("system_prompt_append buildAntigravityChildLaunch must omit --add-dir, got %#v", appendArgs)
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

func TestAntigravityChildLaunchAppendsAdditionalDirsInBothPromptModes(t *testing.T) {
	roleHome := t.TempDir()
	ruleDir := t.TempDir()
	t.Setenv(config.AntigravityAdditionalDirsEnv, strings.Join([]string{roleHome, roleHome}, string(filepath.ListSeparator)))

	appRule := &App{config: Config{
		Args:                         []string{"antigravity-acp"},
		AntigravityRuntimeAccessMode: agentproto.AccessModeAuto,
		AntigravityRuleDir:           ruleDir,
	}}
	ruleArgs, _ := appRule.buildAntigravityChildLaunch()
	if !slices.Equal(ruleArgs, []string{"acp", "--process-per-session", "--disable-telemetry", "--add-dir", ruleDir, "--add-dir", roleHome}) {
		t.Fatalf("rule_file additional dirs = %#v", ruleArgs)
	}

	appAppend := &App{config: Config{
		Args:                           []string{"antigravity-acp"},
		AntigravityRuntimeAccessMode:   agentproto.AccessModeAuto,
		AntigravityPromptInjectionMode: config.AntigravityPromptInjectionAppend,
		AntigravityRuleDir:             ruleDir,
	}}
	appendArgs, _ := appAppend.buildAntigravityChildLaunch()
	if !slices.Equal(appendArgs, []string{"acp", "--process-per-session", "--disable-telemetry", "--add-dir", roleHome}) {
		t.Fatalf("append mode must still keep Role Kit additional dir %q while omitting rule dir, got %#v", roleHome, appendArgs)
	}
}
