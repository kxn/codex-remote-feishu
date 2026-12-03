package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAdminNodeDebugLogsBundleUpgradeAndPortProxy(t *testing.T) {
	app, _, _, ag, _ := setupRemoteE2EHubAndNode(t, "node-admin-dbg", nil)
	ag.SetHarnessUpgrader(func(_ context.Context, backend, ver string) (string, error) {
		return "upgraded " + backend + "@" + ver, nil
	})

	// Test node:local doctor & bundle.
	docRec := doAdminTeamRequest(app, http.MethodGet, "/api/admin/nodes/node:local/doctor", "")
	if docRec.Code != http.StatusOK || !strings.Contains(docRec.Body.String(), "node:local") {
		t.Fatalf("local doctor failed: code=%d body=%s", docRec.Code, docRec.Body.String())
	}
	localBundleRec := doAdminTeamRequest(app, http.MethodPost, "/api/admin/nodes/node:local/bundle", `{}`)
	if localBundleRec.Code != http.StatusOK || !strings.Contains(localBundleRec.Body.String(), "exchange://") {
		t.Fatalf("local bundle failed: code=%d body=%s", localBundleRec.Code, localBundleRec.Body.String())
	}

	// Test remote doctor, procs, logs, bundle, and upgrade.
	remDoc := doAdminTeamRequest(app, http.MethodGet, "/api/admin/nodes/node-admin-dbg/doctor", "")
	if remDoc.Code != http.StatusOK || !strings.Contains(remDoc.Body.String(), "node-admin-dbg") {
		t.Fatalf("remote doctor failed: code=%d body=%s", remDoc.Code, remDoc.Body.String())
	}
	remProcs := doAdminTeamRequest(app, http.MethodGet, "/api/admin/nodes/node-admin-dbg/procs", "")
	if remProcs.Code != http.StatusOK {
		t.Fatalf("remote procs failed: code=%d body=%s", remProcs.Code, remProcs.Body.String())
	}
	remLogs := doAdminTeamRequest(app, http.MethodGet, "/api/admin/nodes/node-admin-dbg/logs?lines=50", "")
	if remLogs.Code != http.StatusOK {
		t.Fatalf("remote logs failed: code=%d body=%s", remLogs.Code, remLogs.Body.String())
	}
	bunRec := doAdminTeamRequest(app, http.MethodPost, "/api/admin/nodes/node-admin-dbg/bundle", `{}`)
	if bunRec.Code != http.StatusOK || !strings.Contains(bunRec.Body.String(), "exchange://") {
		t.Fatalf("remote bundle failed: code=%d body=%s", bunRec.Code, bunRec.Body.String())
	}
	upRec := doAdminTeamRequest(app, http.MethodPost, "/api/admin/nodes/node-admin-dbg/upgrade", `{"backend":"codex"}`)
	if upRec.Code != http.StatusOK || !strings.Contains(upRec.Body.String(), `"upgraded":true`) {
		t.Fatalf("remote upgrade failed: code=%d body=%s", upRec.Code, upRec.Body.String())
	}

	// Test controlled remote port preview proxy over /api/admin/nodes/{id}/proxy/{port}/{rest...}.
	devSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "ok-from-edge:%s", r.URL.Path)
	}))
	defer devSrv.Close()
	parsed, _ := url.Parse(devSrv.URL)
	port, _ := strconv.Atoi(parsed.Port())
	ag.PortAllowlist().Allow(port, time.Minute)

	pxRec := doAdminTeamRequest(app, http.MethodGet, fmt.Sprintf("/api/admin/nodes/node-admin-dbg/proxy/%d/dashboard", port), "")
	if pxRec.Code != http.StatusOK || pxRec.Body.String() != "ok-from-edge:/dashboard" {
		t.Fatalf("remote port proxy failed: code=%d body=%q", pxRec.Code, pxRec.Body.String())
	}
}
