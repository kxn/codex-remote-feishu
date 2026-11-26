package team

import (
	"context"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
)

const sendIntentEmojiType = "OneSecond"

type ReactionClient interface {
	Apply(ctx context.Context, operations []feishu.Operation) error
}

type activeReaction struct {
	gatewayID string
	chatID    string
	messageID string
	emojiType string
}

// SendIntentTracker detects when a running carrier invokes an outbound message
// command (`teamctl msg send` / `teamctl task reply`) and toggles a lightweight
// Feishu message reaction on the triggering user message while composing/sending.
type SendIntentTracker struct {
	client ReactionClient
	mu     sync.Mutex
	active map[string]activeReaction
}

func NewSendIntentTracker(client ReactionClient) *SendIntentTracker {
	return &SendIntentTracker{
		client: client,
		active: map[string]activeReaction{},
	}
}

func (t *SendIntentTracker) SetClient(client ReactionClient) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.client = client
	t.mu.Unlock()
}

// DetectSendIntentCommand inspects command execution snippets and returns true
// when the command appears to invoke `teamctl msg send` or `teamctl task reply`.
func DetectSendIntentCommand(text string) (target string, ok bool) {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return "", false
	}
	if !strings.Contains(lower, "teamctl msg send") &&
		!strings.Contains(lower, "teamctl task reply") &&
		!strings.Contains(lower, "/api/team/v1/msg/send") &&
		!strings.Contains(lower, "/api/team/v1/task/reply") {
		return "", false
	}
	fields := strings.Fields(text)
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if (f == "--to" || f == "--target") && i+1 < len(fields) {
			return strings.Trim(fields[i+1], `"'`), true
		}
		if strings.HasPrefix(f, "--to=") {
			return strings.Trim(strings.TrimPrefix(f, "--to="), `"'`), true
		}
		if strings.HasPrefix(f, "--target=") {
			return strings.Trim(strings.TrimPrefix(f, "--target="), `"'`), true
		}
	}
	return "", true
}

func (t *SendIntentTracker) MarkTyping(ctx context.Context, runID, gatewayID, chatID, messageID string) {
	if t == nil {
		return
	}
	runID = strings.TrimSpace(runID)
	gatewayID = strings.TrimSpace(gatewayID)
	chatID = strings.TrimSpace(chatID)
	messageID = strings.TrimSpace(messageID)
	if runID == "" || gatewayID == "" || chatID == "" || messageID == "" || !strings.HasPrefix(messageID, "om_") {
		return
	}
	t.mu.Lock()
	client := t.client
	if client == nil {
		t.mu.Unlock()
		return
	}
	if _, exists := t.active[runID]; exists {
		t.mu.Unlock()
		return
	}
	rec := activeReaction{
		gatewayID: gatewayID,
		chatID:    chatID,
		messageID: messageID,
		emojiType: sendIntentEmojiType,
	}
	t.active[runID] = rec
	t.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	_ = client.Apply(ctx, []feishu.Operation{{
		Kind:             feishu.OperationAddReaction,
		GatewayID:        rec.gatewayID,
		SurfaceSessionID: groupSurfaceSessionID(rec.gatewayID, rec.chatID),
		ChatID:           rec.chatID,
		MessageID:        rec.messageID,
		EmojiType:        rec.emojiType,
	}})
}

func (t *SendIntentTracker) ClearTyping(ctx context.Context, runID string) {
	if t == nil || strings.TrimSpace(runID) == "" {
		return
	}
	t.mu.Lock()
	client := t.client
	rec, exists := t.active[strings.TrimSpace(runID)]
	if exists {
		delete(t.active, strings.TrimSpace(runID))
	}
	t.mu.Unlock()

	if !exists || client == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = client.Apply(ctx, []feishu.Operation{{
		Kind:             feishu.OperationRemoveReaction,
		GatewayID:        rec.gatewayID,
		SurfaceSessionID: groupSurfaceSessionID(rec.gatewayID, rec.chatID),
		ChatID:           rec.chatID,
		MessageID:        rec.messageID,
		EmojiType:        rec.emojiType,
	}})
}
