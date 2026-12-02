package codexprofile

import (
	"slices"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func TestRuntimeResolverDerivedOAuthAndNativeProfiles(t *testing.T) {
	oauthDerived := config.CodexAPIProfileRecord{
		ID:              "cp_oauth_high",
		CurrentRevision: 2,
		Revisions: []config.CodexAPIProfileSecretConfig{{
			ID: "cp_oauth_high", Revision: 2, CredentialGeneration: 1, ConnectionGeneration: 1,
			Kind: config.CodexProfileKindOAuth, Name: "ChatGPT High",
			Model: "gpt-5.4", ReviewModel: "gpt-5.4-mini", SubagentModel: "gpt-5.4-mini", ReasoningEffort: "high",
		}},
	}
	nativeDerived := config.CodexAPIProfileRecord{
		ID:              "cp_native_low",
		CurrentRevision: 1,
		Revisions: []config.CodexAPIProfileSecretConfig{{
			ID: "cp_native_low", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1,
			Kind: config.CodexProfileKindNative, Name: "Native Low",
			Model: "gpt-5.4", ReasoningEffort: "low",
		}},
	}

	resolver := RuntimeResolver{
		APIProfiles: []config.CodexAPIProfileRecord{oauthDerived, nativeDerived},
		Preference: func(ref state.CodexContextPreferenceRef) (state.ProfileContextPreference, bool) {
			return state.ProfileContextPreference{ProfileID: ref.ProfileID, Revision: ref.Revision, Mode: state.CodexContextModeDefault}, true
		},
		OAuthState: &state.CodexOAuthProfileState{
			ProfileID:      state.OAuthCodexProfileID,
			Revision:       99, // intentionally differs from oauthDerived.CurrentRevision
			AuthGeneration: 7,
			Status:         string(OAuthProbeStatusDetected),
			CapabilitySet:  CodexProfileCapabilitySetV1,
		},
		Native: state.CodexNativeConnectionEvidence{
			Revision:             5,
			ConnectionGeneration: 3,
			ModelProviderID:      "openai",
			ModelEndpointID:      "https://api.openai.com/v1",
		},
		CapabilitySet: CodexProfileCapabilitySetV1,
	}

	oauthProj, err := resolver.Resolve(state.CodexAdmissionRef{
		ProfileRef:           state.CodexProfileRef{ID: "cp_oauth_high", Revision: 2},
		ContextPreferenceRef: state.CodexContextPreferenceRef{ProfileID: "cp_oauth_high", Revision: 1},
	})
	if err != nil {
		t.Fatalf("Resolve(derived oauth): %v", err)
	}
	if oauthProj.Connection.Kind != state.CodexProfileKindOAuth || oauthProj.Connection.ConnectionGeneration != 7 {
		t.Fatalf("unexpected oauth connection: %#v", oauthProj.Connection)
	}
	if oauthProj.Thread.ModelMode != state.CodexThreadValueExplicit || oauthProj.Thread.Model != "gpt-5.4" ||
		oauthProj.Thread.ReasoningMode != state.CodexThreadValueExplicit || oauthProj.Thread.ReasoningEffort != "high" {
		t.Fatalf("unexpected oauth thread policy: %#v", oauthProj.Thread)
	}
	if !slices.Contains(oauthProj.Launch.CLIOverrides, `agents.default_subagent_model="gpt-5.4-mini"`) {
		t.Fatalf("expected subagent model override in launch args: %#v", oauthProj.Launch.CLIOverrides)
	}

	nativeProj, err := resolver.Resolve(state.CodexAdmissionRef{
		ProfileRef:           state.CodexProfileRef{ID: "cp_native_low", Revision: 1},
		ContextPreferenceRef: state.CodexContextPreferenceRef{ProfileID: "cp_native_low", Revision: 1},
	})
	if err != nil {
		t.Fatalf("Resolve(derived native): %v", err)
	}
	if nativeProj.Connection.Kind != state.CodexProfileKindNative || nativeProj.Connection.ConnectionGeneration != 3 {
		t.Fatalf("unexpected native connection: %#v", nativeProj.Connection)
	}
	if nativeProj.Thread.Model != "gpt-5.4" || nativeProj.Thread.ReasoningEffort != "low" {
		t.Fatalf("unexpected native thread policy: %#v", nativeProj.Thread)
	}
	if len(nativeProj.Launch.ClearedEnvKeys) != 0 {
		t.Fatalf("derived native should not clear native env keys: %#v", nativeProj.Launch.ClearedEnvKeys)
	}
}

func TestRuntimeResolverExpandsModelProviderAndPropagatesConnectionGeneration(t *testing.T) {
	record := config.CodexAPIProfileRecord{
		ID:              "cp_proxy",
		CurrentRevision: 1,
		Revisions: []config.CodexAPIProfileSecretConfig{{
			ID: "cp_proxy", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1,
			Kind: config.CodexProfileKindAPI, ProviderID: "mp_1", Name: "Proxy", Model: "gpt-5.4",
		}},
	}
	provider := config.ModelProviderConfig{
		ID: "mp_1", Revision: 1, CredentialGeneration: 1, ConnectionGeneration: 1,
		Name: "OpenAI Resp", Protocol: config.ModelProviderProtocolOpenAIResponses,
		BaseURL: "https://proxy1.example/v1", APIKey: "sk-1",
	}
	resolver := RuntimeResolver{
		APIProfiles:    []config.CodexAPIProfileRecord{record},
		ModelProviders: []config.ModelProviderConfig{provider},
		Preference: func(ref state.CodexContextPreferenceRef) (state.ProfileContextPreference, bool) {
			return state.ProfileContextPreference{ProfileID: ref.ProfileID, Revision: ref.Revision, Mode: state.CodexContextModeDefault}, true
		},
		CapabilitySet: CodexProfileCapabilitySetV1,
	}
	ref := state.CodexAdmissionRef{
		ProfileRef:           state.CodexProfileRef{ID: "cp_proxy", Revision: 1},
		ContextPreferenceRef: state.CodexContextPreferenceRef{ProfileID: "cp_proxy", Revision: 1},
	}
	first, err := resolver.Resolve(ref)
	if err != nil {
		t.Fatalf("Resolve(first): %v", err)
	}
	if first.Connection.ModelEndpointID != "https://proxy1.example/v1" {
		t.Fatalf("unexpected endpoint: %#v", first.Connection)
	}
	if !slices.Contains(first.Launch.SecretChildEnv, CodexProfileAPIKeyEnv+"=sk-1") {
		t.Fatalf("missing expanded api key in SecretChildEnv: %#v", first.Launch.SecretChildEnv)
	}

	// Bumping provider ConnectionGeneration must produce a new ConnectionContractID.
	provider.ConnectionGeneration++
	provider.BaseURL = "https://proxy2.example/v1"
	resolver.ModelProviders = []config.ModelProviderConfig{provider}
	second, err := resolver.Resolve(ref)
	if err != nil {
		t.Fatalf("Resolve(second): %v", err)
	}
	if second.Connection.ConnectionContractID == first.Connection.ConnectionContractID {
		t.Fatalf("expected ConnectionContractID to change when provider ConnectionGeneration bumps")
	}
}
