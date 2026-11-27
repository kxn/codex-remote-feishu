package feishu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/feishuapp"
)

func TestListAppConfiguredScopesReadsConfigSideAndSkipsScopeList(t *testing.T) {
	appID := "cli_configured_scopes"
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"tenant-token"}`))
		case "/open-apis/application/v6/applications/" + appID:
			paths = append(paths, r.URL.Path)
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"app":{"app_id":"cli_configured_scopes","scopes":[{"scope":"im:message","token_types":["tenant"]},{"scope":"calendar:calendar:read","token_types":["user"]},{"scope":"drive:drive","token_types":[]}]}}}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer server.Close()

	scopes, err := ListAppConfiguredScopes(context.Background(), LiveGatewayConfig{
		GatewayID: "main",
		AppID:     appID,
		AppSecret: "secret",
		Domain:    server.URL,
	})
	if err != nil {
		t.Fatalf("ListAppConfiguredScopes: %v", err)
	}
	want := []AppScopeStatus{
		{ScopeName: "im:message", ScopeType: "tenant", GrantStatus: 1},
		{ScopeName: "calendar:calendar:read", ScopeType: "user", GrantStatus: 1},
		{ScopeName: "drive:drive", ScopeType: "tenant", GrantStatus: 1},
	}
	if !reflect.DeepEqual(scopes, want) {
		t.Fatalf("scopes = %#v, want %#v", scopes, want)
	}
	for _, path := range paths {
		if path == "/open-apis/application/v6/scopes" {
			t.Fatalf("scope.list must not be consulted by the configured-scope reader")
		}
	}
}

func TestListAppConfiguredScopesFallsBackToGrantedScopesWhenConfigSideIsUnavailable(t *testing.T) {
	appID := "cli_legacy_scope_fallback"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"tenant-token"}`))
		case "/open-apis/application/v6/applications/" + appID:
			_, _ = w.Write([]byte(`{"code":99991672,"msg":"access denied"}`))
		case "/open-apis/application/v6/scopes":
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"scopes":[{"scope_name":"im:message.group_msg","scope_type":"tenant","grant_status":1}]}}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer server.Close()

	scopes, err := ListAppConfiguredScopes(context.Background(), LiveGatewayConfig{
		GatewayID: "main",
		AppID:     appID,
		AppSecret: "secret",
		Domain:    server.URL,
	})
	if err != nil {
		t.Fatalf("ListAppConfiguredScopes: %v", err)
	}
	want := []AppScopeStatus{{
		ScopeName:   "im:message.group_msg",
		ScopeType:   "tenant",
		GrantStatus: 1,
	}}
	if !reflect.DeepEqual(scopes, want) {
		t.Fatalf("scopes = %#v, want %#v", scopes, want)
	}
}

func TestSetupClientReusePermissionBlockedFallbackAndPlan(t *testing.T) {
	appID := "cli_reused_client_blocked"
	var getCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","tenant_access_token":"tenant-token"}`))
		case "/open-apis/application/v6/applications/" + appID:
			getCalls++
			_, _ = w.Write([]byte(`{"code":99991672,"msg":"no permission: application:application:self_manage"}`))
		case "/open-apis/application/v6/scopes":
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"scopes":[{"scope_name":"im:message.group_msg","scope_type":"tenant","grant_status":1}]}}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer server.Close()

	client := NewSetupClient(SetupClientConfigFromLiveGatewayConfig(LiveGatewayConfig{
		GatewayID: "main",
		AppID:     appID,
		AppSecret: "secret",
		Domain:    server.URL,
	}))
	for i := 0; i < 2; i++ {
		scopes, err := client.ListAppConfiguredScopes(context.Background())
		if err != nil {
			t.Fatalf("call %d ListAppConfiguredScopes: %v", i+1, err)
		}
		if len(scopes) != 1 || scopes[0].ScopeName != "im:message.group_msg" {
			t.Fatalf("call %d scopes = %#v", i+1, scopes)
		}
	}
	if getCalls != 1 {
		t.Fatalf("expected second ListAppConfiguredScopes to hit PermissionBlockedError cache (getCalls=%d, want 1)", getCalls)
	}

	for i := 0; i < 2; i++ {
		plan, err := client.PlanAppAutoConfig(context.Background(), feishuapp.DefaultManifest(), feishuapp.DefaultFixedPolicy())
		if err != nil {
			t.Fatalf("call %d PlanAppAutoConfig error = %v, want actionable permission plan", i+1, err)
		}
		assertAppManagementPermissionPlan(t, plan)
	}
}
