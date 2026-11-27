package feishu

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func TestCheckSDKRespTranslatesNilAndNonSuccessResponses(t *testing.T) {
	broker := NewFeishuCallBroker("gw-1", &lark.Client{})

	if _, err := DoSDK(context.Background(), broker, CallSpec{API: "im.v1.chat.get"}, func(context.Context, *lark.Client) (*larkim.GetChatResp, error) {
		return checkSDKResp[*larkim.GetChatResp]("im.v1.chat.get", nil, nil)
	}); err == nil || !strings.Contains(err.Error(), "returned nil response") {
		t.Fatalf("nil response err = %v, want returned nil response", err)
	}

	resp, err := DoSDK(context.Background(), broker, CallSpec{API: "im.v1.chat.get"}, func(context.Context, *lark.Client) (*larkim.GetChatResp, error) {
		return checkSDKResp("im.v1.chat.get", &larkim.GetChatResp{
			ApiResp: &larkcore.ApiResp{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"X-Tt-Logid": {"log-123"}},
			},
			CodeError: larkcore.CodeError{
				Code: 99991672,
				Msg:  "no permission",
			},
		}, nil)
	})
	if resp == nil {
		t.Fatal("expected non-nil response to preserve request metadata on APIError")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T (%v)", err, err)
	}
	if apiErr.API != "im.v1.chat.get" || apiErr.Code != 99991672 || apiErr.StatusCode != http.StatusForbidden || apiErr.LogID != "log-123" {
		t.Fatalf("unexpected apiErr: %#v", apiErr)
	}

	okResp, err := DoSDK(context.Background(), broker, CallSpec{API: "im.v1.chat.get"}, func(context.Context, *lark.Client) (*larkim.GetChatResp, error) {
		return checkSDKResp("im.v1.chat.get", &larkim.GetChatResp{
			CodeError: larkcore.CodeError{Code: 0},
		}, nil)
	})
	if err != nil || okResp == nil || !okResp.Success() {
		t.Fatalf("unexpected success result: resp=%#v err=%v", okResp, err)
	}
}
