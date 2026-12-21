package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
)

func newPostFileApp(t *testing.T) (*App, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := New(":0", ":0", &recordingGateway{}, serverIdentityForTest())
	app.service.UpsertInstance(&state.InstanceRecord{
		InstanceID: "inst", WorkspaceRoot: root, WorkspaceKey: root, Online: true,
		Threads: map[string]*state.ThreadRecord{"thread": {ThreadID: "thread", CWD: root}},
	})
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionAttachInstance, SurfaceSessionID: "surface", InstanceID: "inst", ChatID: "chat", ActorUserID: "sender"})
	app.service.ApplySurfaceAction(control.Action{Kind: control.ActionUseThread, SurfaceSessionID: "surface", ThreadID: "thread", ActorUserID: "sender"})
	return app, root
}

func postFile(t *testing.T, source, name, contents string) control.ActionFileAttachment {
	t.Helper()
	path := filepath.Join(t.TempDir(), "download")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return control.ActionFileAttachment{SourceMessageID: source, LocalPath: path, FileName: name}
}

func TestPostFilesSteerKeepsOnlyCurrentAttachments(t *testing.T) {
	app, _ := newPostFileApp(t)
	app.applyIngressActionLocked(control.Action{Kind: control.ActionTextMessage, SurfaceSessionID: "surface", ActorUserID: "sender", MessageID: "active", Text: "start"})
	app.service.ApplyAgentEvent("inst", agentproto.Event{Kind: agentproto.EventTurnStarted, ThreadID: "thread", TurnID: "turn", Initiator: agentproto.Initiator{Kind: agentproto.InitiatorUnknown}})
	const text = "请对比两个版本"
	input := agentproto.Input{Type: agentproto.InputText, Text: text}
	events := app.applyIngressActionLocked(control.Action{
		Kind: control.ActionTextMessage, SurfaceSessionID: "surface", ActorUserID: "sender", MessageID: "reply", TargetMessageID: "active", Text: text,
		Inputs: []agentproto.Input{{Type: agentproto.InputText, Text: "<被引用内容>旧消息</被引用内容>"}, input}, SteerInputs: []agentproto.Input{input},
		Files: []control.ActionFileAttachment{postFile(t, "active", "old.html", "original"), postFile(t, "reply", "a.html", "one"), postFile(t, "reply", "b.html", "two")},
	})
	if len(events) != 2 || events[1].Command == nil || events[1].Command.Kind != agentproto.CommandTurnSteer {
		t.Fatalf("expected steer: %#v", events)
	}
	in := events[1].Command.Prompt.Inputs
	if len(in) != 2 || !strings.Contains(in[0].Text, "a.html") || !strings.Contains(in[0].Text, "b.html") || strings.Contains(in[0].Text, "old.html") || in[1].Text != text {
		t.Fatalf("wrong current reply inputs: %#v", in)
	}
	app.service.BindPendingRemoteCommand("surface", "steer")
	ack := app.service.HandleCommandAccepted("inst", agentproto.CommandAck{CommandID: "steer", Accepted: true})
	if len(ack) == 0 || ack[0].TimelineText == nil {
		t.Fatalf("missing supplement: %#v", ack)
	}
	got := ack[0].TimelineText.Text
	if !strings.Contains(got, text) || !strings.Contains(got, "a.html") || !strings.Contains(got, "b.html") || strings.ContainsAny(got, "/\\") || strings.Contains(got, "old.html") || strings.Contains(got, "附带参考文件") {
		t.Fatalf("supplement: %q", got)
	}
}

func TestPostFilesKeepStagedAndSameNameInputs(t *testing.T) {
	app, root := newPostFileApp(t)
	first := postFile(t, "standalone", "first.pdf", "first")
	app.applyIngressActionLocked(control.Action{Kind: control.ActionFileMessage, SurfaceSessionID: "surface", ActorUserID: "sender", MessageID: first.SourceMessageID, LocalPath: first.LocalPath, FileName: first.FileName})
	if len(app.service.Surface("surface").QueueItems) != 0 {
		t.Fatal("standalone file submitted prematurely")
	}
	const name = "版本.html"
	app.applyIngressActionLocked(control.Action{
		Kind: control.ActionTextMessage, SurfaceSessionID: "surface", ActorUserID: "sender", MessageID: "post", Text: "比较",
		Inputs: []agentproto.Input{{Type: agentproto.InputLocalImage, Path: "chart.png"}, {Type: agentproto.InputText, Text: "比较"}},
		Files:  []control.ActionFileAttachment{postFile(t, "post", name, "old"), postFile(t, "post", name, "new")},
	})
	items := app.service.Surface("surface").QueueItems
	if len(items) != 1 {
		t.Fatalf("got %d items", len(items))
	}
	for _, q := range items {
		if len(q.Inputs) != 4 || !strings.Contains(q.Inputs[0].Text, "first.pdf") || q.Inputs[2].Path != "chart.png" || q.Inputs[3].Text != "比较" {
			t.Fatalf("wrong batch: %#v", q.Inputs)
		}
		lines := strings.Split(q.Inputs[1].Text, "\n")
		if len(lines) != 3 {
			t.Fatalf("missing files %q", lines)
		}
		for i, want := range []string{"old", "new"} {
			_, p, ok := strings.Cut(lines[i+1], ": ")
			if !ok || !strings.HasPrefix(p, root+string(filepath.Separator)) {
				t.Fatalf("bad reference: %q", p)
			}
			b, err := os.ReadFile(p)
			if err != nil || string(b) != want {
				t.Fatalf("reference %d, got %q, want %q, err=%v", i, b, want, err)
			}
		}
	}
}
