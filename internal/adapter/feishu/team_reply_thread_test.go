package feishu

import (
	"context"
	"errors"
	"net/http"
	"testing"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func TestExtractRateLimitRecognizes230429(t *testing.T) {
	err := &APIError{
		API:        "im.v1.message.create",
		Code:       230429,
		StatusCode: http.StatusTooManyRequests,
		Msg:        "frequency limit",
	}
	ev, ok := ExtractRateLimit(err)
	if !ok || ev.ErrorCode != 230429 {
		t.Fatalf("ExtractRateLimit(230429) = (%+v, %v)", ev, ok)
	}
}

func TestLiveGatewayReplyInThreadDoesNotFallbackToCreate(t *testing.T) {
	gw := NewLiveGateway(LiveGatewayConfig{GatewayID: "gw-1"})
	var threadCalls, createCalls int
	gw.replyMessageInThreadFn = func(_ context.Context, messageID, msgType, content string) (*larkim.ReplyMessageResp, error) {
		threadCalls++
		if messageID != "om_root" || msgType != "text" {
			t.Fatalf("unexpected thread reply args: msg=%s type=%s content=%s", messageID, msgType, content)
		}
		if threadCalls == 1 {
			id := "om_reply_1"
			return &larkim.ReplyMessageResp{
				CodeError: larkcore.CodeError{Code: 0},
				Data:      &larkim.ReplyMessageRespData{MessageId: &id},
			}, nil
		}
		return nil, &APIError{API: "im.v1.message.reply", Code: 230429, StatusCode: http.StatusTooManyRequests}
	}
	gw.createMessageFn = func(context.Context, string, string, string, string) (*larkim.CreateMessageResp, error) {
		createCalls++
		return nil, errors.New("should not create top-level message")
	}

	ops := []Operation{{
		Kind:             OperationSendText,
		GatewayID:        "gw-1",
		ChatID:           "oc_team",
		ReplyToMessageID: "om_root",
		ReplyInThread:    true,
		Text:             "hello thread",
	}}
	if err := gw.Apply(context.Background(), ops); err != nil {
		t.Fatalf("Apply thread reply failed: %v", err)
	}
	if ops[0].MessageID != "om_reply_1" {
		t.Fatalf("expected MessageID om_reply_1, got %q", ops[0].MessageID)
	}

	if err := gw.Apply(context.Background(), ops); err == nil {
		t.Fatal("expected thread reply error on 2nd call")
	}
	if threadCalls != 2 || createCalls != 0 {
		t.Fatalf("calls thread=%d create=%d, want 2 and 0", threadCalls, createCalls)
	}
}
