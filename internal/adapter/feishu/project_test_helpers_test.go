package feishu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
)

func projectChatTestAPI(t *testing.T, handler http.HandlerFunc) *ProjectChatAPI {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == larkcore.TenantAccessTokenInternalUrlPath {
			_, _ = fmt.Fprint(w, `{"code":0,"tenant_access_token":"project-test-token","expire":7200}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer project-test-token" {
			t.Errorf("wrong bound identity: %q", r.Header.Get("Authorization"))
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	client := lark.NewClient("cli_"+t.Name(), "test-secret", lark.WithOpenBaseUrl(server.URL), lark.WithHttpClient(server.Client()))
	return NewProjectChatAPI(NewFeishuCallBroker("project-test", client))
}

func projectReadJSON(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("decode request: %v", err)
	}
	return body
}
