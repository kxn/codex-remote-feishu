package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func TestSendIMFileUploadsThenCreatesFileMessage(t *testing.T) {
	gateway := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
	var (
		uploadPath     string
		uploadCtx      context.Context
		createMsgType  string
		createContent  string
		createTargetID string
		createTargetTy string
		createCtx      context.Context
	)
	gateway.uploadFilePathFn = func(ctx context.Context, path string) (string, string, error) {
		uploadCtx = ctx
		uploadPath = path
		return "file-key-1", "report.txt", nil
	}
	gateway.createMessageFn = func(ctx context.Context, receiveIDType, receiveID, msgType, content string) (*larkim.CreateMessageResp, error) {
		createCtx = ctx
		createTargetTy = receiveIDType
		createTargetID = receiveID
		createMsgType = msgType
		createContent = content
		return &larkim.CreateMessageResp{
			ApiResp: &larkcore.ApiResp{},
			CodeError: larkcore.CodeError{
				Code: 0,
				Msg:  "ok",
			},
			Data: &larkim.CreateMessageRespData{
				MessageId: stringRef("om-file-1"),
			},
		}, nil
	}

	result, err := gateway.SendIMFile(t.Context(), IMFileSendRequest{
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_1",
		Path:             "/tmp/report.txt",
	})
	if err != nil {
		t.Fatalf("SendIMFile returned error: %v", err)
	}
	if uploadPath != "/tmp/report.txt" {
		t.Fatalf("unexpected uploaded file path: %q", uploadPath)
	}
	if createTargetTy != "chat_id" || createTargetID != "oc_1" || createMsgType != "file" {
		t.Fatalf("unexpected create message target: type=%q id=%q msgType=%q", createTargetTy, createTargetID, createMsgType)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(createContent), &payload); err != nil {
		t.Fatalf("file create content is not valid json: %v", err)
	}
	if payload["file_key"] != "file-key-1" {
		t.Fatalf("unexpected file create payload: %#v", payload)
	}
	if result.FileKey != "file-key-1" || result.FileName != "report.txt" || result.MessageID != "om-file-1" {
		t.Fatalf("unexpected send result: %#v", result)
	}
	if gateway.messages["om-file-1"] != "surface-1" {
		t.Fatalf("expected created file message to be tracked for surface callbacks, got %#v", gateway.messages)
	}
	assertContextHasDeadlineWithin(t, uploadCtx, sendIMFileTimeout)
	assertContextHasDeadlineWithin(t, createCtx, sendIMFileTimeout)
}

func TestSendIMFileReturnsUploadFailure(t *testing.T) {
	gateway := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
	gateway.uploadFilePathFn = func(_ context.Context, _ string) (string, string, error) {
		return "", "", errors.New("size exceeded")
	}

	_, err := gateway.SendIMFile(t.Context(), IMFileSendRequest{
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_1",
		Path:             "/tmp/report.txt",
	})
	var sendErr *IMFileSendError
	if !errors.As(err, &sendErr) || sendErr.Code != IMFileSendErrorUploadFailed {
		t.Fatalf("expected upload failure, got %#v", err)
	}
}

func TestSendIMFileReturnsSendFailure(t *testing.T) {
	gateway := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
	gateway.uploadFilePathFn = func(_ context.Context, path string) (string, string, error) {
		return "file-key-1", filepath.Base(path), nil
	}
	gateway.createMessageFn = func(_ context.Context, _, _, _, _ string) (*larkim.CreateMessageResp, error) {
		return nil, errors.New("network error")
	}

	_, err := gateway.SendIMFile(t.Context(), IMFileSendRequest{
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_1",
		Path:             "/tmp/report.txt",
	})
	var sendErr *IMFileSendError
	if !errors.As(err, &sendErr) || sendErr.Code != IMFileSendErrorSendFailed {
		t.Fatalf("expected send failure, got %#v", err)
	}
}

func TestSendIMFileReplyInThreadRoutesToThreadWithoutFallback(t *testing.T) {
	gateway := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
	gateway.uploadFilePathFn = func(_ context.Context, path string) (string, string, error) {
		return "file-key-thread", filepath.Base(path), nil
	}
	var gotReplyTo, gotType string
	createCalled := false
	gateway.replyMessageInThreadFn = func(_ context.Context, messageID, msgType, _ string) (*larkim.ReplyMessageResp, error) {
		gotReplyTo = messageID
		gotType = msgType
		return &larkim.ReplyMessageResp{
			ApiResp:   &larkcore.ApiResp{},
			CodeError: larkcore.CodeError{Code: 0, Msg: "ok"},
			Data:      &larkim.ReplyMessageRespData{MessageId: stringRef("om-file-thread-1")},
		}, nil
	}
	gateway.createMessageFn = func(_ context.Context, _, _, _, _ string) (*larkim.CreateMessageResp, error) {
		createCalled = true
		return nil, errors.New("should not create top-level message")
	}

	res, err := gateway.SendIMFile(t.Context(), IMFileSendRequest{
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_1",
		Path:             "/tmp/evidence.tar.gz",
		ReplyToMessageID: "om_root_1",
		ReplyInThread:    true,
	})
	if err != nil {
		t.Fatalf("SendIMFile thread error: %v", err)
	}
	if createCalled || gotReplyTo != "om_root_1" || gotType != "file" || res.MessageID != "om-file-thread-1" {
		t.Fatalf("unexpected thread send result: createCalled=%t replyTo=%q type=%q res=%#v", createCalled, gotReplyTo, gotType, res)
	}

	// Failure in thread must not fall back to top-level createMessageFn.
	gateway.replyMessageInThreadFn = func(_ context.Context, _, _, _ string) (*larkim.ReplyMessageResp, error) {
		return nil, errors.New("thread reply failed")
	}
	_, err = gateway.SendIMFile(t.Context(), IMFileSendRequest{
		GatewayID:        "app-1",
		SurfaceSessionID: "surface-1",
		ChatID:           "oc_1",
		Path:             "/tmp/evidence.tar.gz",
		ReplyToMessageID: "om_root_1",
		ReplyInThread:    true,
	})
	var sendErr *IMFileSendError
	if createCalled || !errors.As(err, &sendErr) || sendErr.Code != IMFileSendErrorSendFailed {
		t.Fatalf("expected typed send failure without fallback, createCalled=%t err=%#v", createCalled, err)
	}
}
