package team

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

type stubConsoleLinkIssuer struct {
	async  bool
	result ConsoleLinkResult
	err    error
	called chan string
}

func (s *stubConsoleLinkIssuer) NeedsAsyncPrepare() bool {
	return s.async
}

func (s *stubConsoleLinkIssuer) IssueConsoleLink(_ context.Context, projectID string) (ConsoleLinkResult, error) {
	if s.called != nil {
		s.called <- projectID
	}
	return s.result, s.err
}

func TestGroupIngressConsoleCommandLocalAndAsyncWAN(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := OpenStore(filepath.Join(tmpDir, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	if _, err := store.UpsertRole(ctx, Role{
		ID: "role-lead", Name: "陈策", IsLeader: true, Backend: "codex", GatewayID: "gw-1", BotAppID: "cli_1",
	}); err != nil {
		t.Fatalf("UpsertRole: %v", err)
	}
	coord := NewCoordinator(store, nil, NewWorkspaceManager(tmpDir), NewTokenRegistry(), nil, CoordinatorConfig{StateDir: tmpDir})
	ingress := NewGroupIngress(coord)

	issuer := &stubConsoleLinkIssuer{
		async: false,
		result: ConsoleLinkResult{
			URL:         "http://localhost:9511/console/?project=p1",
			LocalOnly:   true,
			NetworkMode: "local",
		},
	}
	ingress.SetConsoleLinkIssuer(issuer)

	action := control.Action{
		Kind:      control.ActionTextMessage,
		ChatID:    "oc_group_console",
		MessageID: "om_msg_1",
		GatewayID: "gw-1",
		Text:      "/console",
	}
	if cmd, _, ok := parseGroupControlCommand(action); !ok || cmd != "console" {
		t.Fatalf("parseGroupControlCommand(/console) = (%q, %v)", cmd, ok)
	}

	ingress.HandleGroupAction(ctx, action)

	outbox, err := store.ClaimDueOutbox(ctx, time.Now().UTC().Add(time.Minute), 10)
	if err != nil {
		t.Fatalf("ClaimDueOutbox: %v", err)
	}
	if len(outbox) != 1 || outbox[0].MsgKind != OutboxKindCard || !strings.Contains(outbox[0].PayloadJSON, "http://localhost:9511/console/") {
		t.Fatalf("unexpected local /console outbox items: %+v", outbox)
	}

	// Async WAN path sends preparing notice immediately, then card asynchronously.
	asyncIssuer := &stubConsoleLinkIssuer{
		async:  true,
		called: make(chan string, 1),
		result: ConsoleLinkResult{
			URL:         "https://example.trycloudflare.com/g/abc/?t=tok",
			ExpiresAt:   time.Now().UTC().Add(10 * time.Minute),
			NetworkMode: "wan",
		},
	}
	ingress.SetConsoleLinkIssuer(asyncIssuer)
	action.MessageID = "om_msg_2"
	ingress.HandleGroupAction(ctx, action)

	select {
	case <-asyncIssuer.called:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async IssueConsoleLink")
	}

	deadline := time.Now().Add(3 * time.Second)
	foundCard := false
	for !foundCard && time.Now().Before(deadline) {
		items, _ := store.ClaimDueOutbox(ctx, time.Now().UTC().Add(time.Minute), 20)
		for _, item := range items {
			if item.MsgKind == OutboxKindCard && strings.Contains(item.PayloadJSON, "https://example.trycloudflare.com/g/abc/?t=tok") {
				foundCard = true
			}
		}
		if !foundCard {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !foundCard {
		t.Fatal("async /console card never enqueued")
	}

	// Error case surfaces notice cleanly.
	ingress.SetConsoleLinkIssuer(&stubConsoleLinkIssuer{err: errors.New("tunnel disabled")})
	action.MessageID = "om_msg_3"
	ingress.HandleGroupAction(ctx, action)
	items, _ := store.ClaimDueOutbox(ctx, time.Now().UTC().Add(time.Minute), 20)
	if len(items) == 0 || !strings.Contains(items[len(items)-1].PayloadJSON, "tunnel disabled") {
		t.Fatalf("expected error notice in outbox, got %+v", items)
	}
}
