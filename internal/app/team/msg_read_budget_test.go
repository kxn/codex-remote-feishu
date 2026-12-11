package team

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMsgReadEnvelopeBudgetAndCursorAdvance(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, lead, eng := seedTestProject(t, store)
	coord := NewCoordinator(store, nil, NewWorkspaceManager(t.TempDir()), NewTokenRegistry(), &fakeCarrierRuntime{}, CoordinatorConfig{
		StateDir: t.TempDir(),
	})
	h := NewToolHandler(coord)
	if _, err := store.CreateRun(ctx, AgentRun{
		ID:        "run-read-budget",
		ProjectID: proj.ID,
		RoleID:    eng.ID,
		Status:    RunRunning,
	}); err != nil {
		t.Fatal(err)
	}
	tok := coord.Tokens().Issue(RunAuth{RunID: "run-read-budget", ProjectID: proj.ID, RoleID: eng.ID})

	bigBody := strings.Repeat("X", 6000)
	for i := 0; i < 6; i++ {
		if _, _, err := store.AppendMessage(ctx, TeamMessage{
			ProjectID:  proj.ID,
			Target:     "#group",
			SenderType: "agent",
			SenderID:   lead.ID,
			SenderName: lead.Name,
			Kind:       "chat",
			Body:       bigBody,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Default compact=1 enforces DefaultMsgReadMaxBytes without advancing cursor past omitted messages.
	req := httptest.NewRequest(http.MethodGet, "/api/team/v1/msg/read?target=%23group&unread=1&compact=1&limit=20", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("msg/read failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp1 struct {
		OK           bool     `json:"ok"`
		Count        int      `json:"count"`
		Truncated    bool     `json:"truncated"`
		OmittedCount int      `json:"omittedCount"`
		Envelopes    []string `json:"envelopes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if !resp1.Truncated || resp1.OmittedCount == 0 || resp1.Count != len(resp1.Envelopes) || resp1.Count >= 6 {
		t.Fatalf("expected truncated partial batch, got %+v", resp1)
	}
	if !strings.Contains(resp1.Envelopes[0], "teamctl msg read --around") {
		t.Fatalf("expected per-message truncation pointer in first envelope: %s", resp1.Envelopes[0])
	}

	// Subsequent --unread must immediately fetch remaining omitted messages rather than skipping them.
	req2 := httptest.NewRequest(http.MethodGet, "/api/team/v1/msg/read?target=%23group&unread=1&compact=1&limit=20", nil)
	req2.Header.Set("Authorization", "Bearer "+tok)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	var resp2 struct {
		Count     int      `json:"count"`
		Envelopes []string `json:"envelopes"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.Count != resp1.OmittedCount {
		t.Fatalf("expected second unread batch count=%d, got %d", resp1.OmittedCount, resp2.Count)
	}

	// Passing max_bytes=0 returns full untruncated envelope for single message.
	reqFull := httptest.NewRequest(http.MethodGet, "/api/team/v1/msg/read?target=%23group&limit=1&compact=1&max_bytes=0", nil)
	reqFull.Header.Set("Authorization", "Bearer "+tok)
	recFull := httptest.NewRecorder()
	h.ServeHTTP(recFull, reqFull)
	var respFull struct {
		Truncated bool     `json:"truncated"`
		Envelopes []string `json:"envelopes"`
	}
	if err := json.Unmarshal(recFull.Body.Bytes(), &respFull); err != nil {
		t.Fatal(err)
	}
	if respFull.Truncated || len(respFull.Envelopes) != 1 || !strings.Contains(respFull.Envelopes[0], bigBody) {
		t.Fatalf("expected untruncated envelope when max_bytes=0, truncated=%v len=%d", respFull.Truncated, len(respFull.Envelopes[0]))
	}
}
