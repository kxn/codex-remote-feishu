package feishu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	gatewaypkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/gateway"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func testPostMessageEvent(content string) *larkim.P2MessageReceiveV1 {
	event := testTextMessageEvent("evt-post", "om-post", "")
	event.Event.Message.MessageType = stringRef("post")
	event.Event.Message.Content = stringRef(content)
	return event
}

func TestPostFilesWithText(t *testing.T) {
	g := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
	event := testPostMessageEvent(`{"title":"","content":[[{"tag":"text","text":"核对附件","style":[]}]],"content_v2":[[{"tag":"text","text":"核对附件","style":[]}]],"files":[{"file_key":"file-1","file_name":"示例(2).html","is_folder":false}]}`)
	calls := 0
	g.downloadFileFn = func(_ context.Context, mid, key, name string) (string, error) {
		calls++
		if mid != "om-post" || key != "file-1" || name != "示例(2).html" {
			t.Fatalf("wrong resource: %s, %s, %s", mid, key, name)
		}
		return "local-file", nil
	}
	action, ok, err := g.parseMessageEvent(t.Context(), event)
	want := []control.ActionFileAttachment{{SourceMessageID: "om-post", FileName: "示例(2).html", LocalPath: "local-file"}}
	if err != nil || !ok || action.Kind != control.ActionTextMessage || calls != 1 || !slices.Equal(action.Files, want) {
		t.Fatalf("files=%+v calls=%d ok=%v err=%v", action.Files, calls, ok, err)
	}
	if action.Text != "核对附件" || len(action.Inputs) != 1 || action.Inputs[0].Text != action.Text || len(action.SteerInputs) != 1 {
		t.Fatalf("post body duplicated or lost: %+v", action)
	}
}

func TestPostFilesAlongsideImageAndQuote(t *testing.T) {
	g := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
	event := testPostMessageEvent(`{"content":[[{"tag":"img","image_key":"img-1"},{"tag":"text","text":"对比"}]],"files":[{"file_key":"a","file_name":"same.txt"},{"file_key":"b","file_name":"same.txt"}]}`)
	event.Event.Message.ParentId = stringRef("om-parent")
	g.fetchMessageFn = func(_ context.Context, mid string) (*gatewayMessage, error) {
		return &gatewayMessage{MessageID: mid, MessageType: "file", Content: `{"file_key":"quoted","file_name":"original.txt"}`}, nil
	}
	g.downloadImageFn = func(_ context.Context, mid, key string) (string, string, error) { return key, "image/png", nil }
	g.downloadFileFn = func(_ context.Context, mid, key, name string) (string, error) { return mid + "-" + key, nil }
	action, ok, err := g.parseMessageEvent(t.Context(), event)
	want := []control.ActionFileAttachment{
		{SourceMessageID: "om-parent", FileName: "original.txt", LocalPath: "om-parent-quoted"},
		{SourceMessageID: "om-post", FileName: "same.txt", LocalPath: "om-post-a"},
		{SourceMessageID: "om-post", FileName: "same.txt", LocalPath: "om-post-b"},
	}
	if err != nil || !ok || action.TargetMessageID != "om-parent" || !slices.Equal(action.Files, want) {
		t.Fatalf("mixed post: %+v, %v", action, err)
	}
	for _, inputs := range [][]agentproto.Input{action.Inputs, action.SteerInputs} {
		if len(inputs) != 2 || inputs[0].Type != agentproto.InputLocalImage || inputs[0].Path != "img-1" || inputs[1].Text != "对比" {
			t.Fatalf("mixed inputs: %+v", inputs)
		}
	}
}

func TestPostFilesOnlyStagesSingleFile(t *testing.T) {
	g := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
	g.downloadFileFn = func(_ context.Context, mid, key, name string) (string, error) { return "staged", nil }
	event := testPostMessageEvent(`{"content":[],"files":[{"file_key":"f","file_name":"a.txt"}]}`)
	a, ok, err := g.parseMessageEvent(t.Context(), event)
	if err != nil || !ok || a.Kind != control.ActionFileMessage || a.LocalPath != "staged" || a.FileName != "a.txt" || len(a.Inputs) != 0 {
		t.Fatalf("staging: %+v, %v", a, err)
	}
}

func TestPostFilesRejectsInvalidOrIncompleteBatch(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing key", `{"title":"看附件","files":[{"file_key":"  ","file_name":"a"}]}`},
		{"bad field", `{"title":"看附件","files":[{"file_key":1}]}`},
		{"folder", `{"title":"看附件","files":[{"file_key":"ok"},{"file_key":"k","file_name":"dir","is_folder":true}]}`},
		{"no text", `{"content":[],"files":[{"file_key":"a"},{"file_key":"b"}]}`},
		{"no text with image", `{"content":[[{"tag":"img","image_key":"i"}]],"files":[{"file_key":"f"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
			g.downloadFileFn = func(context.Context, string, string, string) (string, error) {
				t.Fatal("invalid post downloaded a file")
				return "", nil
			}
			g.downloadImageFn = func(context.Context, string, string) (string, string, error) {
				return filepath.Join(t.TempDir(), "img"), "image/png", nil
			}
			if _, ok, err := g.parseMessageEvent(t.Context(), testPostMessageEvent(tc.body)); err == nil || ok {
				t.Fatalf("must fail before dispatch: ok=%v err=%v", ok, err)
			}
		})
	}
}

func TestPostFilesPartialDownloadStopsDispatchAndNotifies(t *testing.T) {
	g := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	image := filepath.Join(dir, "image")
	g.downloadImageFn = func(context.Context, string, string) (string, string, error) {
		return image, "image/png", os.WriteFile(image, []byte("image"), 0600)
	}
	g.downloadFileFn = func(_ context.Context, mid, key, name string) (string, error) {
		if key == "b" {
			return "", errors.New("internal details")
		}
		return first, os.WriteFile(first, []byte("a"), 0600)
	}
	env := g.inboundEnv()
	result := make(chan string, 1)
	env.DeliverAsyncInboundFailure = func(_ context.Context, _, _, _, mid, body string) { result <- mid + " " + body }
	dispatch := func(context.Context, control.Action) error { result <- "dispatched"; return nil }
	lane := gatewaypkg.NewSurfaceInboundLane(t.Context(), env, dispatch)
	event := testPostMessageEvent(`{"title":"对比","content":[[{"tag":"img","image_key":"i"}]],"files":[{"file_key":"a","file_name":"a.txt"},{"file_key":"b","file_name":"b.txt"}]}`)
	if err := gatewaypkg.HandleInboundMessageEvent(t.Context(), env, event, lane, dispatch); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-result:
		if !strings.HasPrefix(got, "om-post ") || !strings.Contains(got, "附件") || strings.Contains(got, "internal details") {
			t.Fatalf("wrong outcome: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no attachment failure notice")
	}
	for _, path := range []string{first, image} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("incomplete download %q survived: %v", path, err)
		}
	}
}

func TestPostFilesEmptyArrayUsesStandardPostFailureNotice(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty array", `{"title":"图","content":[[{"tag":"img","image_key":"i"}]],"files":[]}`},
		{"null files", `{"title":"图","content":[[{"tag":"img","image_key":"i"}]],"files":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewLiveGateway(LiveGatewayConfig{GatewayID: "app-1"})
			g.downloadImageFn = func(context.Context, string, string) (string, string, error) {
				return "", "", errors.New("image download failed")
			}
			env := g.inboundEnv()
			result := make(chan string, 1)
			env.DeliverAsyncInboundFailure = func(_ context.Context, _, _, _, mid, body string) { result <- mid + " " + body }
			dispatch := func(context.Context, control.Action) error { result <- "dispatched"; return nil }
			lane := gatewaypkg.NewSurfaceInboundLane(t.Context(), env, dispatch)
			event := testPostMessageEvent(tc.body)
			if err := gatewaypkg.HandleInboundMessageEvent(t.Context(), env, event, lane, dispatch); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-result:
				if !strings.HasPrefix(got, "om-post ") || !strings.Contains(got, "图文消息") || strings.Contains(got, "附件") {
					t.Fatalf("wrong failure notice: %q", got)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("no failure notice")
			}
		})
	}
}
