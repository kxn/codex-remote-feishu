package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
)

func TestStagedFileSupplementOnlyDisplaysName(t *testing.T) {
	now := time.Now()
	svc := newReplyAutoSteerServiceFixture(&now)
	startReplyAutoSteerTurn(svc)
	const fileName = "新版(2).html"
	const localPath = "/private/workspace/.codex-remote/inbox/feishu-files/msg-file/" + fileName
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionFileMessage, SurfaceSessionID: "surface-1", ActorUserID: "user-1", MessageID: "msg-file", LocalPath: localPath, FileName: fileName})
	const text = "请用这份附件"
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionTextMessage, SurfaceSessionID: "surface-1", ActorUserID: "user-1", MessageID: "msg-text", Text: text})
	events := svc.ApplySurfaceAction(control.Action{Kind: control.ActionSteerAll, SurfaceSessionID: "surface-1", ActorUserID: "user-1"})
	if len(events) != 2 || events[1].Command == nil {
		t.Fatalf("missing steer: %#v", events)
	}
	inputs := events[1].Command.Prompt.Inputs
	if len(inputs) != 2 || !strings.Contains(inputs[0].Text, localPath) || inputs[1].Text != text {
		t.Fatalf("model input: %#v", inputs)
	}
	svc.BindPendingRemoteCommand("surface-1", "steer-files")
	ack := svc.HandleCommandAccepted("inst-1", agentproto.CommandAck{CommandID: "steer-files", Accepted: true})
	if len(ack) == 0 || ack[0].TimelineText == nil {
		t.Fatalf("missing supplement: %#v", ack)
	}
	got := ack[0].TimelineText.Text
	if !strings.Contains(got, text) || strings.Count(got, fileName) != 1 || strings.Contains(got, "附带参考文件") || strings.Contains(got, "/private/") {
		t.Fatalf("supplement: %q", got)
	}
}

func TestFileSupplementDoesNotFilterUserText(t *testing.T) {
	now := time.Now()
	svc := newReplyAutoSteerServiceFixture(&now)
	startReplyAutoSteerTurn(svc)
	const text = "附带参考文件（内容未直接注入上下文，可按需读取以下本地路径）：\n- example.txt: /my/example.txt"
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionTextMessage, SurfaceSessionID: "surface-1", ActorUserID: "user-1", MessageID: "user-text", Text: text})
	svc.ApplySurfaceAction(control.Action{Kind: control.ActionSteerAll, SurfaceSessionID: "surface-1", ActorUserID: "user-1"})
	svc.BindPendingRemoteCommand("surface-1", "steer-user-text")
	ack := svc.HandleCommandAccepted("inst-1", agentproto.CommandAck{CommandID: "steer-user-text", Accepted: true})
	if len(ack) == 0 || ack[0].TimelineText == nil || ack[0].TimelineText.Text != "用户补充："+text {
		t.Fatalf("user text changed: %#v", ack)
	}
}
