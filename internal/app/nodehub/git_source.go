package nodehub

import (
	"bytes"
	"context"
	"net/http"

	"github.com/kxn/codex-remote-feishu/internal/app/gitworkspace"
)

// Receive-pack responses are small status frames. Keep them until source refs
// have been reconciled so a following preparation cannot observe stale role refs
// as the successful result of an unrelated-source bootstrap.
type gitRelayResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *gitRelayResponse) Header() http.Header { return r.header }
func (r *gitRelayResponse) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}
func (r *gitRelayResponse) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(data)
}

func serveGitReceiveWithSourceReconciliation(ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, backend http.Handler) {
	response := &gitRelayResponse{header: make(http.Header)}
	err := gitworkspace.UpdateTeamSource(ctx, repo, func() error { backend.ServeHTTP(response, r); return nil })
	if err != nil {
		writeNodeJSON(w, http.StatusInternalServerError, map[string]any{"error": "git_source_reconciliation_failed", "message": err.Error()})
		return
	}
	for key, values := range response.header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	status := response.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(response.body.Bytes())
}
