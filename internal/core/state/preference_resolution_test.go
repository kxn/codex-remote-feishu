package state

import (
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestBotCapabilitySettingsZeroValueAndNodeHelpers(t *testing.T) {
	legacy, ok := NormalizeBotCapabilitySettingsRecord(BotCapabilitySettingsRecord{
		GatewayID:   "app-1",
		ProductMode: ProductModeNormal,
		Backend:     agentproto.BackendCodex,
	})
	if !ok {
		t.Fatal("expected legacy record to normalize")
	}
	expectedLegacy := BotCapabilitySettingsRecord{
		GatewayID:      "app-1",
		ProductMode:    ProductModeNormal,
		Backend:        agentproto.BackendCodex,
		CodexProfileID: DefaultCodexProfileID,
		PlanMode:       PlanModeSettingOff,
	}
	if legacy != expectedLegacy {
		t.Fatalf("legacy zero-value compatibility drifted: got %#v want %#v", legacy, expectedLegacy)
	}
	if got := EffectiveBotNodeID(legacy); got != "node:local" {
		t.Fatalf("EffectiveBotNodeID(empty) = %q, want node:local", got)
	}
	if got := EffectiveBotNodeLockMode(legacy); got != "flexible" {
		t.Fatalf("EffectiveBotNodeLockMode(empty) = %q, want flexible", got)
	}
	if got := EffectiveBotRemoteModelSource(legacy); got != "node_local" {
		t.Fatalf("EffectiveBotRemoteModelSource(empty) = %q, want node_local", got)
	}

	if got := NormalizeBotNodeID(" local "); got != "node:local" {
		t.Fatalf("NormalizeBotNodeID(local) = %q, want node:local", got)
	}
	if got := NormalizeBotNodeID(" NODE:LOCAL "); got != "node:local" {
		t.Fatalf("NormalizeBotNodeID(NODE:LOCAL) = %q, want node:local", got)
	}
	if got := NormalizeBotNodeID(" mac-studio "); got != "mac-studio" {
		t.Fatalf("NormalizeBotNodeID(mac-studio) = %q, want mac-studio", got)
	}
	if got := NormalizeBotNodeLockMode(" PINNED "); got != "pinned" {
		t.Fatalf("NormalizeBotNodeLockMode(PINNED) = %q, want pinned", got)
	}
	if got := NormalizeBotNodeLockMode(" FLEXIBLE "); got != "flexible" {
		t.Fatalf("NormalizeBotNodeLockMode(FLEXIBLE) = %q, want flexible", got)
	}
	if got := NormalizeBotRemoteModelSource(" HUB_DISPATCH "); got != "hub_dispatch" {
		t.Fatalf("NormalizeBotRemoteModelSource(HUB_DISPATCH) = %q, want hub_dispatch", got)
	}
	if got := NormalizeBotRemoteModelSource(" NODE_LOCAL "); got != "node_local" {
		t.Fatalf("NormalizeBotRemoteModelSource(NODE_LOCAL) = %q, want node_local", got)
	}

	populated, ok := NormalizeBotCapabilitySettingsRecord(BotCapabilitySettingsRecord{
		GatewayID:              " app-2 ",
		ProductMode:            ProductModeNormal,
		Backend:                agentproto.BackendOpenCode,
		NodeID:                 " local ",
		NodeLockMode:           " PINNED ",
		RemoteModelSource:      " hub_dispatch ",
		RemoteLocalProfileName: " op-fast ",
		RemoteHubProviderID:    " mp_1 ",
		RemoteHubModel:         " gpt-5.4 ",
		DesiredAccessMode:      " PLAN ",
		DesiredReasoningEffort: " XHIGH ",
	})
	if !ok {
		t.Fatal("expected populated record to normalize")
	}
	if populated.NodeID != "node:local" || populated.NodeLockMode != "pinned" || populated.RemoteModelSource != "hub_dispatch" {
		t.Fatalf("normalized node/model fields = %#v", populated)
	}
	if populated.RemoteLocalProfileName != "op-fast" || populated.RemoteHubProviderID != "mp_1" || populated.RemoteHubModel != "gpt-5.4" {
		t.Fatalf("normalized remote fields = %#v", populated)
	}
	if populated.DesiredAccessMode != "plan" || populated.DesiredReasoningEffort != "xhigh" {
		t.Fatalf("normalized desired preferences = %q / %q", populated.DesiredAccessMode, populated.DesiredReasoningEffort)
	}
	if EffectiveBotNodeLockMode(populated) != "pinned" || EffectiveBotRemoteModelSource(populated) != "hub_dispatch" {
		t.Fatalf("effective helpers did not reflect normalized fields: %#v", populated)
	}
}

func TestResolveEffectiveAccessModeBaselineAcrossAllBackends(t *testing.T) {
	allBackends := []agentproto.Backend{
		agentproto.BackendCodex,
		agentproto.BackendClaude,
		agentproto.BackendOpenCode,
		agentproto.BackendAntigravity,
		agentproto.BackendDeepSeek,
	}

	for _, backend := range allBackends {
		for _, mode := range []string{"full_access", "confirm", "read_only"} {
			eff, plan, note := ResolveEffectiveAccessMode(backend, mode, "")
			if eff != mode || plan || note != "" {
				t.Fatalf("ResolveEffectiveAccessMode(%s, %q) = (%q, %v, %q), want (%q, false, empty)",
					backend, mode, eff, plan, note, mode)
			}
		}

		// Alias handling
		eff, plan, note := ResolveEffectiveAccessMode(backend, "full", "")
		if eff != agentproto.AccessModeFullAccess || plan || note != "" {
			t.Fatalf("ResolveEffectiveAccessMode(%s, full) = (%q, %v, %q)", backend, eff, plan, note)
		}
		eff, plan, note = ResolveEffectiveAccessMode(backend, "read-only", "")
		if eff != AccessModeReadOnly || plan || note != "" {
			t.Fatalf("ResolveEffectiveAccessMode(%s, read-only) = (%q, %v, %q)", backend, eff, plan, note)
		}

		// Empty desired & empty global default -> confirm
		eff, plan, note = ResolveEffectiveAccessMode(backend, "", "")
		if eff != agentproto.AccessModeConfirm || plan || note != "" {
			t.Fatalf("ResolveEffectiveAccessMode(%s, empty) = (%q, %v, %q)", backend, eff, plan, note)
		}
	}
}

func TestResolveEffectiveAccessModePriorityAndUnsupportedMappings(t *testing.T) {
	// Priority: desired > globalDefault > confirm
	if eff, plan, note := ResolveEffectiveAccessMode(agentproto.BackendOpenCode, "full_access", "confirm"); eff != "full_access" || plan || note != "" {
		t.Fatalf("desired must override globalDefault: got (%q, %v, %q)", eff, plan, note)
	}
	if eff, plan, note := ResolveEffectiveAccessMode(agentproto.BackendOpenCode, "", "full_access"); eff != "full_access" || plan || note != "" {
		t.Fatalf("empty desired must fall back to globalDefault: got (%q, %v, %q)", eff, plan, note)
	}
	if eff, plan, note := ResolveEffectiveAccessMode(agentproto.BackendOpenCode, "default", "full_access"); eff != "full_access" || plan || note != "" {
		t.Fatalf("'default' desired must fall back to globalDefault: got (%q, %v, %q)", eff, plan, note)
	}

	// Plan mode supported vs unsupported (DeepSeek)
	for _, backend := range []agentproto.Backend{
		agentproto.BackendCodex,
		agentproto.BackendClaude,
		agentproto.BackendOpenCode,
		agentproto.BackendAntigravity,
	} {
		eff, plan, note := ResolveEffectiveAccessMode(backend, "plan", "")
		if eff != agentproto.AccessModeConfirm || !plan || note != "" {
			t.Fatalf("ResolveEffectiveAccessMode(%s, plan) = (%q, %v, %q), want (confirm, true, empty)", backend, eff, plan, note)
		}
	}
	if eff, plan, note := ResolveEffectiveAccessMode(agentproto.BackendDeepSeek, "plan", ""); eff != agentproto.AccessModeConfirm || plan || note == "" {
		t.Fatalf("DeepSeek must map unsupported plan to confirm with note, got (%q, %v, %q)", eff, plan, note)
	}

	// accept_edits supported on Claude & Antigravity, mapped on Codex/OpenCode/DeepSeek
	for _, backend := range []agentproto.Backend{agentproto.BackendClaude, agentproto.BackendAntigravity} {
		if eff, plan, note := ResolveEffectiveAccessMode(backend, "accept_edits", ""); eff != "accept_edits" || plan || note != "" {
			t.Fatalf("%s accept_edits = (%q, %v, %q)", backend, eff, plan, note)
		}
	}
	for _, backend := range []agentproto.Backend{agentproto.BackendCodex, agentproto.BackendOpenCode, agentproto.BackendDeepSeek} {
		if eff, plan, note := ResolveEffectiveAccessMode(backend, "accept-edits", ""); eff != agentproto.AccessModeConfirm || plan || note == "" {
			t.Fatalf("%s accept-edits must map to confirm with note, got (%q, %v, %q)", backend, eff, plan, note)
		}
	}

	// auto supported on Antigravity, mapped on others
	if eff, plan, note := ResolveEffectiveAccessMode(agentproto.BackendAntigravity, "auto", ""); eff != "auto" || plan || note != "" {
		t.Fatalf("Antigravity auto = (%q, %v, %q)", eff, plan, note)
	}
	for _, backend := range []agentproto.Backend{agentproto.BackendCodex, agentproto.BackendClaude, agentproto.BackendOpenCode, agentproto.BackendDeepSeek} {
		if eff, plan, note := ResolveEffectiveAccessMode(backend, "auto", ""); eff != agentproto.AccessModeConfirm || plan || note == "" {
			t.Fatalf("%s auto must map to confirm with note, got (%q, %v, %q)", backend, eff, plan, note)
		}
	}

	// Unknown explicit mode
	if eff, plan, note := ResolveEffectiveAccessMode(agentproto.BackendCodex, "weird_mode", "full_access"); eff != agentproto.AccessModeConfirm || plan || note == "" {
		t.Fatalf("unsupported desired mode should map to confirm with note, got (%q, %v, %q)", eff, plan, note)
	}
}

func TestResolveEffectiveReasoningEffort(t *testing.T) {
	// Priority & unset
	if eff, note := ResolveEffectiveReasoningEffort([]string{"low", "medium", "high"}, "", ""); eff != "" || note != "" {
		t.Fatalf("unset reasoning = (%q, %q), want empty", eff, note)
	}
	if eff, note := ResolveEffectiveReasoningEffort([]string{"low", "medium", "high"}, "high", "low"); eff != "high" || note != "" {
		t.Fatalf("desired over global = (%q, %q), want (high, empty)", eff, note)
	}
	if eff, note := ResolveEffectiveReasoningEffort([]string{"low", "medium", "high"}, "", "medium"); eff != "medium" || note != "" {
		t.Fatalf("global fallback = (%q, %q), want (medium, empty)", eff, note)
	}

	// Exact match (case-insensitive / whitespace)
	if eff, note := ResolveEffectiveReasoningEffort([]string{"low", "high", "max"}, " HIGH ", ""); eff != "high" || note != "" {
		t.Fatalf("exact match = (%q, %q), want (high, empty)", eff, note)
	}

	// Closest rank with tie-break toward LOWER rank
	// off(0) < minimal(1) < low(2) < medium(3) < high(4) < xhigh(5) < max(6)
	tests := []struct {
		name      string
		supported []string
		desired   string
		global    string
		want      string
		wantNote  bool
	}{
		{
			name:      "deepseek-v4-flash medium ties low vs high -> low",
			supported: []string{"low", "high", "max"},
			desired:   "medium",
			want:      "low",
			wantNote:  true,
		},
		{
			name:      "gpt-5.4 max -> xhigh",
			supported: []string{"low", "medium", "high", "xhigh"},
			desired:   "max",
			want:      "xhigh",
			wantNote:  true,
		},
		{
			name:      "claude xhigh ties high vs max -> high",
			supported: []string{"low", "medium", "high", "max"},
			desired:   "xhigh",
			want:      "high",
			wantNote:  true,
		},
		{
			name:      "minimal ties off vs low -> off",
			supported: []string{"off", "low", "high"},
			desired:   "minimal",
			want:      "off",
			wantNote:  true,
		},
		{
			name:      "off when only low..max supported -> low",
			supported: []string{"low", "medium", "high", "max"},
			desired:   "off",
			want:      "low",
			wantNote:  true,
		},
		{
			name:      "global default mapped to closest",
			supported: []string{"low", "high"},
			desired:   "",
			global:    "medium",
			want:      "low",
			wantNote:  true,
		},
		{
			name:      "empty supported with desired -> empty with note",
			supported: nil,
			desired:   "high",
			want:      "",
			wantNote:  true,
		},
		{
			name:      "empty supported with only global default -> empty without note",
			supported: nil,
			desired:   "",
			global:    "high",
			want:      "",
			wantNote:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, note := ResolveEffectiveReasoningEffort(tc.supported, tc.desired, tc.global)
			if got != tc.want {
				t.Fatalf("effective = %q, want %q (note=%q)", got, tc.want, note)
			}
			if tc.wantNote && note == "" {
				t.Fatalf("expected non-empty note for (%v, %q, %q)", tc.supported, tc.desired, tc.global)
			}
			if !tc.wantNote && note != "" {
				t.Fatalf("expected empty note, got %q", note)
			}
		})
	}
}
