package team

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestOutboxWorkerRetryable230429SucceedsWithBackoff(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 2, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := now

	item, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: "gw-1", ChatID: "oc_chat_1", MsgKind: OutboxKindText,
		PayloadJSON: `{"text":"hello"}`, NextRetryAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	attempts := 0
	worker := NewOutboxWorker(store, OutboxSenderFunc(func(_ context.Context, it OutboxItem) (string, bool, error) {
		attempts++
		if attempts < 3 {
			return "", true, errors.New("feishu 230429 rate limited")
		}
		return "om_sent_3", false, nil
	}), OutboxConfig{
		MaxAttempts: 5,
		BaseBackoff: time.Second,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return clock
		},
	})

	if n, err := worker.DrainOnce(ctx); err != nil || n != 1 {
		t.Fatalf("attempt 1 drain=(%d,%v)", n, err)
	}
	got, err := store.GetOutboxItem(ctx, item.ID)
	if err != nil || got.Status != OutboxPending || got.Attempts != 1 || !got.NextRetryAt.Equal(now.Add(time.Second)) {
		t.Fatalf("after attempt 1 = %+v err=%v", got, err)
	}

	if n, err := worker.DrainOnce(ctx); err != nil || n != 0 {
		t.Fatalf("too-early drain should process 0 items, got (%d,%v)", n, err)
	}

	mu.Lock()
	clock = now.Add(time.Second)
	mu.Unlock()
	if n, err := worker.DrainOnce(ctx); err != nil || n != 1 {
		t.Fatalf("attempt 2 drain=(%d,%v)", n, err)
	}
	got, err = store.GetOutboxItem(ctx, item.ID)
	if err != nil || got.Status != OutboxPending || got.Attempts != 2 || !got.NextRetryAt.Equal(now.Add(3*time.Second)) {
		t.Fatalf("after attempt 2 = %+v err=%v", got, err)
	}

	mu.Lock()
	clock = now.Add(3 * time.Second)
	mu.Unlock()
	if n, err := worker.DrainOnce(ctx); err != nil || n != 1 {
		t.Fatalf("attempt 3 drain=(%d,%v)", n, err)
	}
	got, err = store.GetOutboxItem(ctx, item.ID)
	if err != nil || got.Status != OutboxSent || got.ExternalMsgID != "om_sent_3" || got.Attempts != 3 {
		t.Fatalf("after attempt 3 = %+v err=%v", got, err)
	}
}

func TestOutboxWorkerExhaustionConvergesWithoutBlockingOtherChats(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 2, 0, 0, 0, time.UTC)
	clock := now

	failingItem, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: "gw-1", ChatID: "oc_broken", MsgKind: OutboxKindText,
		PayloadJSON: `{"text":"fail"}`, NextRetryAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	healthyItem, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: "gw-1", ChatID: "oc_healthy", MsgKind: OutboxKindText,
		PayloadJSON: `{"text":"ok"}`, NextRetryAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	worker := NewOutboxWorker(store, OutboxSenderFunc(func(_ context.Context, it OutboxItem) (string, bool, error) {
		if it.ChatID == "oc_broken" {
			return "", true, errors.New("230429 persistent throttle")
		}
		return "om_healthy_1", false, nil
	}), OutboxConfig{
		MaxAttempts: 3,
		BaseBackoff: time.Second,
		Now:         func() time.Time { return clock },
	})

	if _, err := worker.DrainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	gotHealthy, err := store.GetOutboxItem(ctx, healthyItem.ID)
	if err != nil || gotHealthy.Status != OutboxSent {
		t.Fatalf("healthy chat blocked by broken chat: %+v err=%v", gotHealthy, err)
	}

	clock = clock.Add(time.Second)
	_, _ = worker.DrainOnce(ctx)
	clock = clock.Add(2 * time.Second)
	_, _ = worker.DrainOnce(ctx)

	gotFailing, err := store.GetOutboxItem(ctx, failingItem.ID)
	if err != nil || gotFailing.Status != OutboxFailed || gotFailing.Attempts != 3 || gotFailing.LastError == "" {
		t.Fatalf("broken item did not converge to failed: %+v err=%v", gotFailing, err)
	}
}

func TestOutboxWorkerNonRetryableFailsImmediately(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	item, err := store.EnqueueOutbox(ctx, OutboxItem{
		GatewayID: "gw-1", ChatID: "oc_chat_1", MsgKind: OutboxKindCard,
		PayloadJSON: `{"card":true}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	worker := NewOutboxWorker(store, OutboxSenderFunc(func(_ context.Context, _ OutboxItem) (string, bool, error) {
		return "", false, errors.New("invalid chat_id")
	}), OutboxConfig{MaxAttempts: 5})

	if _, err := worker.DrainOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetOutboxItem(ctx, item.ID)
	if err != nil || got.Status != OutboxFailed || got.Attempts != 1 || got.LastError != "invalid chat_id" {
		t.Fatalf("got = %+v err=%v", got, err)
	}
}
