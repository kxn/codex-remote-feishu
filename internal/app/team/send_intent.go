package team

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
)

const (
	sendIntentEmojiType = "OneSecond"
	pickupEmojiType     = "LOOKS"
)

type ReactionClient interface {
	Apply(ctx context.Context, operations []feishu.Operation) error
}

type activeReaction struct {
	gatewayID string
	chatID    string
	messageID string
	emojiType string
}

type pendingReaction struct {
	rec     activeReaction
	applied bool
	removed bool
}

// SendIntentTracker detects when a running carrier invokes an outbound message
// command (`teamctl msg send` / `teamctl task reply`) and toggles a lightweight
// Feishu message reaction on the triggering user message while composing/sending.
type SendIntentTracker struct {
	client ReactionClient
	mu     sync.Mutex
	active map[string]*pendingReaction
	pickup map[string]*pendingReaction
}

func NewSendIntentTracker(client ReactionClient) *SendIntentTracker {
	return &SendIntentTracker{
		client: client,
		active: map[string]*pendingReaction{},
		pickup: map[string]*pendingReaction{},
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

// MarkPickedUp adds an immediate 👀 (LOOKS) reaction as soon as a human
// message is picked up by a carrier run, avoiding multi-second silence.
func (t *SendIntentTracker) MarkPickedUp(ctx context.Context, runID, gatewayID, chatID, messageID string) {
	runID = strings.TrimSpace(runID)
	entry, client, ok := t.preparePickup(runID, gatewayID, chatID, messageID)
	if !ok {
		return
	}
	t.executePickup(ctx, client, runID, entry)
}

// MarkPickedUpAsync reserves the pickup entry synchronously so concurrent
// ClearTyping never leaves a dangling LOOKS reaction, then calls Feishu async.
func (t *SendIntentTracker) MarkPickedUpAsync(runID, gatewayID, chatID, messageID string) {
	runID = strings.TrimSpace(runID)
	entry, client, ok := t.preparePickup(runID, gatewayID, chatID, messageID)
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		t.executePickup(ctx, client, runID, entry)
	}()
}

func (t *SendIntentTracker) preparePickup(runID, gatewayID, chatID, messageID string) (*pendingReaction, ReactionClient, bool) {
	if t == nil {
		return nil, nil, false
	}
	gatewayID = strings.TrimSpace(gatewayID)
	chatID = strings.TrimSpace(chatID)
	messageID = strings.TrimSpace(messageID)
	if runID == "" || gatewayID == "" || chatID == "" || !strings.HasPrefix(messageID, "om_") {
		return nil, nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.client == nil {
		return nil, nil, false
	}
	if t.pickup == nil {
		t.pickup = map[string]*pendingReaction{}
	}
	if _, exists := t.pickup[runID]; exists {
		return nil, nil, false
	}
	entry := &pendingReaction{
		rec: activeReaction{
			gatewayID: gatewayID,
			chatID:    chatID,
			messageID: messageID,
			emojiType: pickupEmojiType,
		},
	}
	t.pickup[runID] = entry
	return entry, t.client, true
}

func (t *SendIntentTracker) executePickup(ctx context.Context, client ReactionClient, runID string, entry *pendingReaction) {
	err := t.applyReactionOp(ctx, client, feishu.OperationAddReaction, entry.rec)
	t.mu.Lock()
	if err != nil {
		if t.pickup[runID] == entry {
			delete(t.pickup, runID)
		}
		t.mu.Unlock()
		return
	}
	entry.applied = true
	shouldRemove := entry.removed
	if shouldRemove && t.pickup[runID] == entry {
		delete(t.pickup, runID)
	}
	t.mu.Unlock()
	if shouldRemove {
		rmCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = t.applyReactionOp(rmCtx, client, feishu.OperationRemoveReaction, entry.rec)
	}
}

func (t *SendIntentTracker) prepareTyping(runID, gatewayID, chatID, messageID string) (*pendingReaction, ReactionClient, bool) {
	if t == nil {
		return nil, nil, false
	}
	gatewayID = strings.TrimSpace(gatewayID)
	chatID = strings.TrimSpace(chatID)
	messageID = strings.TrimSpace(messageID)
	if runID == "" || gatewayID == "" || chatID == "" || !strings.HasPrefix(messageID, "om_") {
		return nil, nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.client == nil {
		return nil, nil, false
	}
	if t.active == nil {
		t.active = map[string]*pendingReaction{}
	}
	if _, exists := t.active[runID]; exists {
		return nil, nil, false
	}
	entry := &pendingReaction{
		rec: activeReaction{
			gatewayID: gatewayID,
			chatID:    chatID,
			messageID: messageID,
			emojiType: sendIntentEmojiType,
		},
	}
	t.active[runID] = entry
	return entry, t.client, true
}

func (t *SendIntentTracker) MarkTyping(ctx context.Context, runID, gatewayID, chatID, messageID string) {
	runID = strings.TrimSpace(runID)
	entry, client, ok := t.prepareTyping(runID, gatewayID, chatID, messageID)
	if !ok {
		return
	}
	err := t.applyReactionOp(ctx, client, feishu.OperationAddReaction, entry.rec)
	t.mu.Lock()
	if err != nil {
		if t.active[runID] == entry {
			delete(t.active, runID)
		}
		t.mu.Unlock()
		return
	}
	entry.applied = true
	shouldRemove := entry.removed
	if shouldRemove && t.active[runID] == entry {
		delete(t.active, runID)
	}
	t.mu.Unlock()
	if shouldRemove {
		rmCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = t.applyReactionOp(rmCtx, client, feishu.OperationRemoveReaction, entry.rec)
	}
}

func (t *SendIntentTracker) ClearTyping(ctx context.Context, runID string) {
	runID = strings.TrimSpace(runID)
	if t == nil || runID == "" {
		return
	}
	t.mu.Lock()
	client := t.client
	var toRemove []activeReaction
	if entry := t.active[runID]; entry != nil {
		entry.removed = true
		if entry.applied {
			delete(t.active, runID)
			toRemove = append(toRemove, entry.rec)
		}
	}
	if entry := t.pickup[runID]; entry != nil {
		entry.removed = true
		if entry.applied {
			delete(t.pickup, runID)
			toRemove = append(toRemove, entry.rec)
		}
	}
	t.mu.Unlock()

	if len(toRemove) == 0 || client == nil {
		return
	}
	for _, rec := range toRemove {
		_ = t.applyReactionOp(ctx, client, feishu.OperationRemoveReaction, rec)
	}
}

func (t *SendIntentTracker) applyReactionOp(ctx context.Context, client ReactionClient, kind feishu.OperationKind, rec activeReaction) error {
	if client == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return client.Apply(ctx, []feishu.Operation{{
		Kind:             kind,
		GatewayID:        rec.gatewayID,
		SurfaceSessionID: groupSurfaceSessionID(rec.gatewayID, rec.chatID),
		ChatID:           rec.chatID,
		MessageID:        rec.messageID,
		EmojiType:        rec.emojiType,
	}})
}

// NormalizeReactionEmoji maps friendly aliases (`eyes`, `thumbsup`, `done`, ...)
// to Feishu reaction emoji types while passing through exact Feishu codes.
func NormalizeReactionEmoji(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	switch strings.ToLower(trimmed) {
	case "eyes", "look", "looking":
		return "LOOKS"
	case "thumbsup", "thumbs_up", "+1", "like":
		return "THUMBSUP"
	case "done", "check", "checkmark":
		return "DONE"
	case "ok":
		return "OK"
	case "heart":
		return "HEART"
	case "thinking":
		return "THINKING"
	case "clap", "applause":
		return "APPLAUSE"
	default:
		return trimmed
	}
}

func (t *SendIntentTracker) ApplyMessageReaction(ctx context.Context, gatewayID, chatID, messageID, emojiType string, remove bool) (bool, error) {
	emoji := NormalizeReactionEmoji(emojiType)
	gatewayID = strings.TrimSpace(gatewayID)
	chatID = strings.TrimSpace(chatID)
	messageID = strings.TrimSpace(messageID)
	if t == nil || emoji == "" || gatewayID == "" || chatID == "" || !strings.HasPrefix(messageID, "om_") {
		return false, nil
	}
	t.mu.Lock()
	client := t.client
	t.mu.Unlock()
	if client == nil {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	kind := feishu.OperationAddReaction
	if remove {
		kind = feishu.OperationRemoveReaction
	}
	if err := client.Apply(ctx, []feishu.Operation{{
		Kind:             kind,
		GatewayID:        gatewayID,
		SurfaceSessionID: groupSurfaceSessionID(gatewayID, chatID),
		ChatID:           chatID,
		MessageID:        messageID,
		EmojiType:        emoji,
	}}); err != nil {
		return false, err
	}
	return true, nil
}
