package daemon

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

func TestDaemonExchangePreviewResolverAndStreamingDownload(t *testing.T) {
	stateDir := t.TempDir()
	app := New(":0", ":0", &recordingGateway{}, agentproto.ServerIdentity{})
	app.ConfigureAdmin(AdminRuntimeOptions{
		AdminListenHost: "127.0.0.1",
		AdminListenPort: "9501",
		AdminURL:        "http://127.0.0.1:9501/admin/",
		SetupURL:        "http://127.0.0.1:9501/setup",
	})
	app.SetExternalAccess(ExternalAccessRuntimeConfig{
		Settings: externalAccessSettingsView{
			NetworkMode:       "local",
			ListenHost:        "127.0.0.1",
			ListenPort:        0,
			DefaultLinkTTL:    10 * time.Minute,
			DefaultSessionTTL: 10 * time.Minute,
			ProviderKind:      "disabled",
		},
	})
	defer app.Shutdown(context.Background())

	previewer := previewpkg.NewDriveMarkdownPreviewer(nil, previewpkg.MarkdownPreviewConfig{
		CacheDir:  t.TempDir(),
		StatePath: filepath.Join(t.TempDir(), "preview-state.json"),
		GatewayID: "gw-lead",
	})
	app.SetFinalBlockPreviewer(previewer)

	tr, err := app.EnableTeamRuntime(TeamRuntimeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("EnableTeamRuntime: %v", err)
	}
	ctx := context.Background()
	proj, err := tr.Store.CreateProject(ctx, team.Project{Name: "exch-e2e", ChatID: "oc_exch_daemon"})
	if err != nil {
		t.Fatal(err)
	}
	otherProj, err := tr.Store.CreateProject(ctx, team.Project{Name: "other", ChatID: "oc_other"})
	if err != nil {
		t.Fatal(err)
	}

	viewPy, err := exchangeStoreAdapter{store: tr.Exchange}.PutStream(ctx, team.ExchangePutInput{
		ProjectID:      proj.ID,
		UploaderNodeID: "linux-deepl2",
		Filename:       "analyze.py",
		MimeType:       "application/octet-stream",
		Scope:          "artifact",
	}, bytes.NewBufferString("print('ok')\n"))
	if err != nil {
		t.Fatal(err)
	}
	viewBin, err := exchangeStoreAdapter{store: tr.Exchange}.PutStream(ctx, team.ExchangePutInput{
		ProjectID:      proj.ID,
		UploaderNodeID: "linux-deepl2",
		Filename:       "bundle.tar.gz",
		MimeType:       "application/octet-stream",
		Scope:          "artifact",
	}, bytes.NewBuffer([]byte{0x1f, 0x8b, 0x08, 0x00, 0xaa, 0xbb}))
	if err != nil {
		t.Fatal(err)
	}

	resolver := app.makeExchangePreviewResolver()
	preq := previewpkg.FinalBlockPreviewRequest{
		GatewayID:        "gw-lead",
		SurfaceSessionID: "feishu:gw-lead:chat:" + proj.ChatID,
		ChatID:           proj.ChatID,
		PreviewGrantKey:  "msg-card-1",
	}

	resPy, err := resolver(ctx, team.ExchangePreviewResolveRequest{
		ProjectID:   proj.ID,
		ExchangeURI: viewPy.URI,
		PreviewReq:  preq,
	})
	if err != nil {
		t.Fatalf("resolve py: %v", err)
	}
	if resPy.Kind != "web" || !strings.Contains(resPy.URL, "/preview/s/") {
		t.Fatalf("unexpected py resolve result: %+v", resPy)
	}

	resBin, err := resolver(ctx, team.ExchangePreviewResolveRequest{
		ProjectID:   proj.ID,
		ExchangeURI: viewBin.URI,
		PreviewReq:  preq,
	})
	if err != nil {
		t.Fatalf("resolve bin: %v", err)
	}
	if resBin.Kind != "download" || !strings.Contains(resBin.URL, "/preview/s/") {
		t.Fatalf("unexpected bin resolve result: %+v", resBin)
	}

	// Cross-project reference must be blocked.
	resCross, err := resolver(ctx, team.ExchangePreviewResolveRequest{
		ProjectID:   otherProj.ID,
		ExchangeURI: viewBin.URI,
		PreviewReq:  preq,
	})
	if err != nil || !resCross.Forbidden {
		t.Fatalf("expected cross-project forbidden=true, got err=%v res=%+v", err, resCross)
	}

	// Serve landing page and streaming download via ServeWebPreview directly from Exchange CAS.
	parts := strings.Split(strings.TrimSpace(resBin.URL), "/")
	scopeID, prevID := parts[len(parts)-2], parts[len(parts)-1]
	pageRec := httptest.NewRecorder()
	if ok := previewer.ServeWebPreview(pageRec, httptest.NewRequest(http.MethodGet, "/preview/s/"+scopeID+"/"+prevID, nil), scopeID, prevID, false); !ok {
		t.Fatal("expected binary preview landing page")
	}
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "bundle.tar.gz") {
		t.Fatalf("unexpected landing page (%d): %s", pageRec.Code, pageRec.Body.String())
	}

	dlRec := httptest.NewRecorder()
	if ok := previewer.ServeWebPreview(dlRec, httptest.NewRequest(http.MethodGet, "/preview/s/"+scopeID+"/"+prevID+"/download", nil), scopeID, prevID, true); !ok {
		t.Fatal("expected binary streaming download")
	}
	if dlRec.Code != http.StatusOK || dlRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected download headers: code=%d hdr=%v", dlRec.Code, dlRec.Header())
	}
}
