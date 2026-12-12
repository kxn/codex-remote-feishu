package agentproto

import "testing"

func TestLegacyCodexDefaultCapabilitiesDoNotAssumeModelCatalog(t *testing.T) {
	caps := DefaultCapabilitiesForBackend(BackendCodex)
	if caps.ModelCatalog || caps.PromptPrediction {
		t.Fatalf("legacy codex defaults must not assume model catalog or prompt prediction support: %#v", caps)
	}
	if !caps.ThreadsRefresh || !caps.TurnSteer || !caps.RequestRespond || !caps.ResumeByThreadID || !caps.VSCodeMode {
		t.Fatalf("expected existing codex defaults to stay enabled, got %#v", caps)
	}
}

func TestExplicitModelCatalogCapabilityIsPreserved(t *testing.T) {
	caps := EffectiveCapabilitiesForBackend(BackendCodex, Capabilities{ModelCatalog: true})
	if !caps.ModelCatalog {
		t.Fatalf("expected explicit model catalog support to be preserved, got %#v", caps)
	}
}

func TestOpenCodeBackendIdentityAndCapabilities(t *testing.T) {
	if got := NormalizeBackend(BackendOpenCode); got != BackendOpenCode {
		t.Fatalf("NormalizeBackend(opencode) = %q, want %q", got, BackendOpenCode)
	}
	if got := BackendDisplayName(BackendOpenCode); got != "OpenCode" {
		t.Fatalf("BackendDisplayName(opencode) = %q", got)
	}
	caps := DefaultCapabilitiesForBackend(BackendOpenCode)
	if !caps.ThreadsRefresh || !caps.RequestRespond || !caps.SessionCatalog || !caps.ResumeByThreadID || !caps.RequiresCWDForResume {
		t.Fatalf("opencode required capabilities missing: %#v", caps)
	}
	if caps.TurnSteer || caps.VSCodeMode || caps.ModelCatalog {
		t.Fatalf("opencode default capabilities should not overstate unsupported features: %#v", caps)
	}
}

func TestParseBackendDistinguishesEmptyLegacyDefaultFromUnknown(t *testing.T) {
	if got, ok := ParseBackend(""); got != BackendCodex || !ok {
		t.Fatalf("ParseBackend(empty) = %q/%v, want codex/true", got, ok)
	}
	if got, ok := ParseBackend(" OPENCODE "); got != BackendOpenCode || !ok {
		t.Fatalf("ParseBackend(opencode) = %q/%v, want opencode/true", got, ok)
	}
	if got, ok := ParseBackend(" ANTIGRAVITY "); got != BackendAntigravity || !ok {
		t.Fatalf("ParseBackend(antigravity) = %q/%v, want antigravity/true", got, ok)
	}
	if got, ok := ParseBackend(" agy "); got != BackendAntigravity || !ok {
		t.Fatalf("ParseBackend(agy) = %q/%v, want antigravity/true", got, ok)
	}
	if got, ok := ParseBackend(" DEEPSEEK "); got != BackendDeepSeek || !ok {
		t.Fatalf("ParseBackend(deepseek) = %q/%v, want deepseek/true", got, ok)
	}
	if got, ok := ParseBackend(" dsh "); got != BackendDeepSeek || !ok {
		t.Fatalf("ParseBackend(dsh) = %q/%v, want deepseek/true", got, ok)
	}
	if got, ok := ParseBackend(" codex-live "); got != BackendCodexLive || !ok {
		t.Fatalf("ParseBackend(codex-live) = %q/%v, want codex-live/true", got, ok)
	}
	if got, ok := ParseBackend(" live "); got != BackendCodexLive || !ok {
		t.Fatalf("ParseBackend(live) = %q/%v, want codex-live/true", got, ok)
	}
	if got, ok := ParseBackend("mystery"); got != "" || ok {
		t.Fatalf("ParseBackend(unknown) = %q/%v, want empty/false", got, ok)
	}
}

func TestCodexLiveBackendIdentityAndCapabilities(t *testing.T) {
	if got := NormalizeBackend("codex_live"); got != BackendCodexLive {
		t.Fatalf("NormalizeBackend(codex_live) = %q, want %q", got, BackendCodexLive)
	}
	if got := BackendDisplayName(BackendCodexLive); got != "Codex Live" {
		t.Fatalf("BackendDisplayName(codex-live) = %q", got)
	}
	caps := DefaultCapabilitiesForBackend(BackendCodexLive)
	if !caps.ThreadsRefresh || !caps.TurnSteer || !caps.ThreadShellCommand || !caps.RequestRespond || !caps.SessionCatalog || !caps.ModelCatalog || !caps.ResumeByThreadID || !caps.PromptPrediction {
		t.Fatalf("codex-live required capabilities missing: %#v", caps)
	}
	if caps.VSCodeMode {
		t.Fatalf("codex-live should not set legacy VSCodeMode: %#v", caps)
	}
}

func TestAntigravityBackendIdentityAndCapabilities(t *testing.T) {
	if got := NormalizeBackend("agy"); got != BackendAntigravity {
		t.Fatalf("NormalizeBackend(agy) = %q, want %q", got, BackendAntigravity)
	}
	if got := BackendDisplayName(BackendAntigravity); got != "Antigravity" {
		t.Fatalf("BackendDisplayName(antigravity) = %q", got)
	}
	caps := DefaultCapabilitiesForBackend(BackendAntigravity)
	if !caps.ThreadsRefresh || !caps.TurnSteer || !caps.RequestRespond || !caps.SessionCatalog || !caps.ModelCatalog || !caps.ResumeByThreadID || !caps.RequiresCWDForResume {
		t.Fatalf("antigravity required capabilities missing: %#v", caps)
	}
	if caps.ThreadShellCommand || caps.PromptPrediction || caps.VSCodeMode {
		t.Fatalf("antigravity default capabilities should not overstate unsupported features: %#v", caps)
	}
}

func TestDeepSeekBackendIdentityAndCapabilities(t *testing.T) {
	if got := NormalizeBackend("dsh"); got != BackendDeepSeek {
		t.Fatalf("NormalizeBackend(dsh) = %q, want %q", got, BackendDeepSeek)
	}
	if got := BackendDisplayName(BackendDeepSeek); got != "DeepSeek Harness" {
		t.Fatalf("BackendDisplayName(deepseek) = %q", got)
	}
	caps := DefaultCapabilitiesForBackend(BackendDeepSeek)
	if !caps.ThreadsRefresh || !caps.RequestRespond || !caps.SessionCatalog || !caps.ModelCatalog || !caps.ResumeByThreadID || !caps.RequiresCWDForResume {
		t.Fatalf("deepseek required capabilities missing: %#v", caps)
	}
	if caps.TurnSteer || caps.ThreadShellCommand || caps.PromptPrediction || caps.VSCodeMode {
		t.Fatalf("deepseek default capabilities should not overstate unsupported features: %#v", caps)
	}
}

func TestEffectiveHelloBackendPreservesUnknownBackend(t *testing.T) {
	hello := Hello{Instance: InstanceHello{Backend: Backend(" mystery "), CodexProfileID: "team-proxy"}}
	if got := EffectiveHelloBackend(hello); got != Backend("mystery") {
		t.Fatalf("EffectiveHelloBackend unknown = %q, want mystery", got)
	}
	caps := EffectiveHelloCapabilities(hello)
	if caps.VSCodeMode || caps.ThreadsRefresh || caps.TurnSteer {
		t.Fatalf("unknown hello backend inherited codex defaults: %#v", caps)
	}
}

func TestNormalizeAccessModeDistinguishesAutoEditFromAuto(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{input: "accept-edits", want: AccessModeAcceptEdits},
		{input: "accept_edits", want: AccessModeAcceptEdits},
		{input: "auto_edit", want: AccessModeAcceptEdits},
		{input: "auto-edit", want: AccessModeAcceptEdits},
		{input: "auto", want: AccessModeAuto},
		{input: "full", want: AccessModeFullAccess},
		{input: "confirm", want: AccessModeConfirm},
	}
	for _, tc := range cases {
		if got := NormalizeAccessMode(tc.input); got != tc.want {
			t.Fatalf("NormalizeAccessMode(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}
