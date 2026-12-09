package control

import (
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestResolveFeishuTextCommandCarriesCatalogProvenance(t *testing.T) {
	resolved, ok := ResolveFeishuTextCommand(CatalogContext{Backend: agentproto.BackendClaude}, "/mode vscode")
	if !ok {
		t.Fatal("expected /mode vscode to resolve")
	}
	if resolved.FamilyID != FeishuCommandMode {
		t.Fatalf("family id = %q, want %q", resolved.FamilyID, FeishuCommandMode)
	}
	if resolved.VariantID != "mode.claude.normal" {
		t.Fatalf("variant id = %q", resolved.VariantID)
	}
	if resolved.Backend != agentproto.BackendClaude {
		t.Fatalf("backend = %q, want %q", resolved.Backend, agentproto.BackendClaude)
	}
	if resolved.Action.CatalogFamilyID != FeishuCommandMode || resolved.Action.CatalogVariantID != resolved.VariantID || resolved.Action.CatalogBackend != agentproto.BackendClaude {
		t.Fatalf("unexpected action provenance: %#v", resolved.Action)
	}
}

func TestParseFeishuTextActionDoesNotFreezeCatalogProvenance(t *testing.T) {
	action, ok := ParseFeishuTextActionWithoutCatalog("/mode claude")
	if !ok {
		t.Fatal("expected /mode claude to parse")
	}
	if action.Kind != ActionModeCommand || action.CommandID != FeishuCommandMode {
		t.Fatalf("unexpected parsed action: %#v", action)
	}
	if action.CatalogFamilyID != "" || action.CatalogVariantID != "" || action.CatalogBackend != "" {
		t.Fatalf("expected raw parser to leave catalog provenance unset, got %#v", action)
	}
}

func TestResolveFeishuActionCatalogFallsBackToActionKind(t *testing.T) {
	resolved, ok := ResolveFeishuActionCatalog(CatalogContext{Backend: agentproto.BackendClaude}, Action{
		Kind: ActionShowCommandHelp,
	})
	if !ok {
		t.Fatal("expected action kind fallback to resolve")
	}
	if resolved.FamilyID != FeishuCommandHelp {
		t.Fatalf("family id = %q, want %q", resolved.FamilyID, FeishuCommandHelp)
	}
	if resolved.Action.CatalogBackend != agentproto.BackendClaude {
		t.Fatalf("backend = %q, want %q", resolved.Action.CatalogBackend, agentproto.BackendClaude)
	}
}

func TestResolveFeishuActionCatalogRewritesLegacyDefaultVariantToContextualIdentity(t *testing.T) {
	resolved, ok := ResolveFeishuActionCatalog(CatalogContext{Backend: agentproto.BackendClaude}, Action{
		Kind:             ActionModeCommand,
		CatalogFamilyID:  FeishuCommandMode,
		CatalogVariantID: defaultFeishuCommandDisplayVariantID(FeishuCommandMode),
		CatalogBackend:   agentproto.BackendClaude,
	})
	if !ok {
		t.Fatal("expected legacy catalog payload to resolve")
	}
	if resolved.FamilyID != FeishuCommandMode {
		t.Fatalf("family id = %q, want %q", resolved.FamilyID, FeishuCommandMode)
	}
	if resolved.VariantID != "mode.claude.normal" {
		t.Fatalf("variant id = %q, want %q", resolved.VariantID, "mode.claude.normal")
	}
	if resolved.Action.CatalogVariantID != "mode.claude.normal" {
		t.Fatalf("action catalog variant = %q, want %q", resolved.Action.CatalogVariantID, "mode.claude.normal")
	}
}

func TestHasStrictFeishuCommandCatalogProvenanceRejectsLegacyDefaultVariant(t *testing.T) {
	if HasStrictFeishuCommandCatalogProvenance(Action{
		CatalogFamilyID:  FeishuCommandMode,
		CatalogVariantID: defaultFeishuCommandDisplayVariantID(FeishuCommandMode),
		CatalogBackend:   agentproto.BackendClaude,
	}) {
		t.Fatal("expected legacy default variant to fail strict provenance check")
	}
	if !HasStrictFeishuCommandCatalogProvenance(Action{
		CatalogFamilyID:  FeishuCommandMode,
		CatalogVariantID: "mode.claude.normal",
		CatalogBackend:   agentproto.BackendClaude,
	}) {
		t.Fatal("expected contextual variant to pass strict provenance check")
	}
}

func TestMatchesFeishuCommandCatalogContextRequiresExactCurrentContext(t *testing.T) {
	action := Action{
		CatalogFamilyID:  FeishuCommandMode,
		CatalogVariantID: "mode.claude.normal",
		CatalogBackend:   agentproto.BackendClaude,
	}
	if !MatchesFeishuCommandCatalogContext(action, CatalogContext{
		Backend:     agentproto.BackendClaude,
		ProductMode: "normal",
	}) {
		t.Fatal("expected matching current context to pass")
	}
	if MatchesFeishuCommandCatalogContext(action, CatalogContext{
		Backend:     agentproto.BackendCodex,
		ProductMode: "normal",
	}) {
		t.Fatal("expected backend mismatch to fail")
	}
	primaryAction := Action{
		CatalogFamilyID:  FeishuCommandPrimary,
		CatalogVariantID: "primary.codex.normal.user.unknown.unknown",
		CatalogBackend:   agentproto.BackendCodex,
	}
	if MatchesFeishuCommandCatalogContext(primaryAction, CatalogContext{
		Backend:          agentproto.BackendCodex,
		ProductMode:      "normal",
		SurfaceScopeKind: string(CatalogSurfaceScopeKindChat),
		PrimaryBotState:  string(CatalogPrimaryBotStateNone),
	}) {
		t.Fatal("expected surface scope mismatch to fail")
	}
}

func TestPrimaryCommandVariantTracksSurfaceAndPrimaryState(t *testing.T) {
	userVariant := FeishuCommandVariantIDForContext(FeishuCommandPrimary, CatalogContext{
		SurfaceScopeKind:       string(CatalogSurfaceScopeKindUser),
		PrimaryBotState:        string(CatalogPrimaryBotStateUnknown),
		PrimaryPermissionState: string(CatalogPrimaryPermissionStateUnknown),
	})
	chatNoneVariant := FeishuCommandVariantIDForContext(FeishuCommandPrimary, CatalogContext{
		SurfaceScopeKind:       string(CatalogSurfaceScopeKindChat),
		PrimaryBotState:        string(CatalogPrimaryBotStateNone),
		PrimaryPermissionState: string(CatalogPrimaryPermissionStateUnknown),
	})
	chatCurrentVariant := FeishuCommandVariantIDForContext(FeishuCommandPrimary, CatalogContext{
		SurfaceScopeKind:       string(CatalogSurfaceScopeKindChat),
		PrimaryBotState:        string(CatalogPrimaryBotStateCurrent),
		PrimaryPermissionState: string(CatalogPrimaryPermissionStateUnknown),
	})

	if userVariant == chatNoneVariant || chatNoneVariant == chatCurrentVariant {
		t.Fatalf("primary variants should distinguish scope/state: user=%q none=%q current=%q", userVariant, chatNoneVariant, chatCurrentVariant)
	}
	if want := "primary.codex.normal.chat.none.unknown"; chatNoneVariant != want {
		t.Fatalf("chat none primary variant = %q, want %q", chatNoneVariant, want)
	}
}

func TestMatchesFeishuCommandCatalogContextRejectsStalePrimaryState(t *testing.T) {
	action := Action{
		CatalogFamilyID:  FeishuCommandPrimary,
		CatalogVariantID: "primary.codex.normal.chat.none.unknown",
		CatalogBackend:   agentproto.BackendCodex,
	}
	if !MatchesFeishuCommandCatalogContext(action, CatalogContext{
		SurfaceScopeKind:       string(CatalogSurfaceScopeKindChat),
		PrimaryBotState:        string(CatalogPrimaryBotStateNone),
		PrimaryPermissionState: string(CatalogPrimaryPermissionStateUnknown),
	}) {
		t.Fatal("expected matching primary menu state to pass")
	}
	if MatchesFeishuCommandCatalogContext(action, CatalogContext{
		SurfaceScopeKind:       string(CatalogSurfaceScopeKindChat),
		PrimaryBotState:        string(CatalogPrimaryBotStateCurrent),
		PrimaryPermissionState: string(CatalogPrimaryPermissionStateUnknown),
	}) {
		t.Fatal("expected stale primary menu state to fail")
	}
}
