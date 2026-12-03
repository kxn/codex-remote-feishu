package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func TestCommentaryMarkdownPayloadPreservesCommand(t *testing.T) {
	command := "(umask 077; sudo /bin/sh -c 'for f in $(ls -t /var/log/netcap/cap-en0-*.pcap* | head -n 3); do /usr/sbin/tcpdump -nn -tttt -S -r \"$f\" \"tcp and host 192.0.2.10 and host 198.51.100.20\"; done' > \"$HOME/codex-stall/capture.txt\")"
	for _, codeOnly := range []bool{false, true} {
		for _, attention := range []bool{false, true} {
			t.Run(fmt.Sprintf("code=%t/attention=%t", codeOnly, attention), func(t *testing.T) {
				body := "请在 **目标机器的终端** 执行：\n\n```sh\n" + command + "\n```\n\n- 完成后回复 `已完成`。\n"
				block := render.Block{Kind: render.BlockAssistantMarkdown, Text: body}
				if codeOnly {
					block = render.Block{Kind: render.BlockAssistantCode, Language: "bash", Text: command + "\n  "}
					body = "```bash\n" + block.Text + "\n```"
				}
				op := NewProjector().ProjectEvent("oc-private", eventcontract.Event{
					Kind: eventcontract.KindBlockCommitted, GatewayID: "bot-1",
					SurfaceSessionID: "feishu:bot-1:user:ou-1", SourceMessageID: "om-source", Block: &block,
				})[0]
				if attention {
					op.AttentionUserID = "ou-1"
				}
				kind, content, err := sendTextPayload(op)
				if err != nil || kind != "post" {
					t.Fatalf("expected Markdown post, got kind=%q err=%v", kind, err)
				}
				var post feishuLocalizedPostContent
				if err := json.Unmarshal([]byte(content), &post); err != nil {
					t.Fatal(err)
				}
				rows := post.ZhCN.Content
				wantRows := 1
				if attention {
					wantRows++
					if len(rows) == 0 || len(rows[0]) != 1 || rows[0][0].Tag != "at" || rows[0][0].UserID != "ou-1" {
						t.Fatalf("mention must be separate from Markdown: %#v", rows)
					}
				}
				if len(rows) != wantRows || len(rows[len(rows)-1]) != 1 {
					t.Fatalf("Markdown must occupy its own paragraph: %#v", rows)
				}
				node := rows[len(rows)-1][0]
				if node.Tag != "md" || node.Text != body {
					t.Fatalf("Markdown/command changed during delivery: %#v", node)
				}
			})
		}
	}
}

func TestCommentaryReplyPolicyKeepsGroupAndFinalAnchors(t *testing.T) {
	for _, tc := range []struct {
		name, surface string
		final, reply  bool
	}{
		{"private progress", "feishu:bot-1:user:ou-1", false, false},
		{"private final", "feishu:bot-1:user:ou-1", true, true},
		{"group progress", "feishu:bot-1:chat:oc-room", false, true},
		{"unknown scope", "surface-1", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := NewProjector().ProjectEvent("oc-1", eventcontract.Event{
				Kind: eventcontract.KindBlockCommitted, SurfaceSessionID: tc.surface, SourceMessageID: "om-source",
				Meta:  eventcontract.EventMeta{MessageDelivery: eventcontract.ReplyThreadAppendOnlyDelivery()},
				Block: &render.Block{Kind: render.BlockAssistantMarkdown, Text: "继续检查。", Final: tc.final},
			})[0]
			if (op.ReplyToMessageID == "om-source") != tc.reply {
				t.Fatalf("unexpected reply anchor: %q", op.ReplyToMessageID)
			}
		})
	}
}

func TestCommentaryOversizedPostKeepsFullText(t *testing.T) {
	body := "  ```bash\n" + strings.Repeat("\\\"\\n", 3500) + "\n```\n  "
	if len(body) >= 30_000 {
		t.Fatal("fixture must exercise JSON expansion, not raw text length")
	}
	for _, attention := range []string{"", "ou-1"} {
		t.Run(attention, func(t *testing.T) {
			op := NewProjector().ProjectEvent("oc-1", eventcontract.Event{
				Kind:  eventcontract.KindBlockCommitted,
				Block: &render.Block{Kind: render.BlockAssistantMarkdown, Text: body},
			})[0]
			op.AttentionUserID = attention
			kind, content, err := sendTextPayload(op)
			if err != nil || kind != "text" {
				t.Fatalf("oversized post must retain the larger text transport: kind=%s err=%v", kind, err)
			}
			var payload feishuTextContent
			if err := json.Unmarshal([]byte(content), &payload); err != nil {
				t.Fatal(err)
			}
			want := body
			if attention != "" {
				want = "<at user_id=\"ou-1\"></at>\n" + body
			}
			if payload.Text != want {
				t.Fatal("oversized fallback truncated or rewrote the content/mention")
			}
		})
	}
}

func TestCommentaryCodeFenceCannotBeClosedByContent(t *testing.T) {
	body := "cat <<'EOF'\n```\n````\nEOF\n  "
	op := NewProjector().ProjectEvent("oc-1", eventcontract.Event{
		Kind:  eventcontract.KindBlockCommitted,
		Block: &render.Block{Kind: render.BlockAssistantCode, Language: "bash", Text: body},
	})[0]
	if op.Text != "`````bash\n"+body+"\n`````" {
		t.Fatalf("code fence must preserve content and outlast embedded backticks: %q", op.Text)
	}
}

func TestCommentaryQuotedPostPreservesCode(t *testing.T) {
	for _, code := range []string{"\n  if True:\n    print(1)\n  ", "cat <<'EOF'\n```\nEOF\n  "} {
		t.Run(code, func(t *testing.T) {
			// Feishu also returns the original Markdown in content_v2; don't duplicate it.
			body, err := json.Marshal(map[string]any{
				"content":    [][]feishuPostNode{{{Tag: "code_block", Language: "python", Text: code}}},
				"content_v2": [][]feishuPostNode{{{Tag: "md", Text: "original Markdown"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			inputs, text, err := (&LiveGateway{}).parsePostInputs(t.Context(), "om-commentary", string(body))
			if err != nil {
				t.Fatal(err)
			}
			fence := "```"
			if strings.Contains(code, "```") {
				fence = "````"
			}
			want := fence + "python\n" + code + "\n" + fence
			if text != want || len(inputs) != 1 || inputs[0].Text != want {
				t.Fatalf("quoted post changed/duplicated code: text=%q inputs=%#v", text, inputs)
			}
		})
	}
}

func TestCommentaryDeliveryRetainsBotAndSurfaceOwnership(t *testing.T) {
	for _, bot := range []string{"bot-1", "bot-2"} {
		t.Run(bot, func(t *testing.T) {
			gateway := NewLiveGateway(LiveGatewayConfig{GatewayID: bot})
			surface := "feishu:" + bot + ":user:ou-1"
			gateway.replyMessageFn = func(context.Context, string, string, string) (*larkim.ReplyMessageResp, error) {
				t.Fatal("private commentary must not repeat the source quote")
				return nil, nil
			}
			gateway.createMessageFn = func(_ context.Context, targetType, target, kind, content string) (*larkim.CreateMessageResp, error) {
				if targetType != "chat_id" || target != "oc-"+bot || kind != "post" {
					t.Fatalf("unexpected delivery target: %s %s %s", targetType, target, kind)
				}
				return &larkim.CreateMessageResp{ApiResp: &larkcore.ApiResp{}, Data: &larkim.CreateMessageRespData{MessageId: stringRef("om-" + bot)}}, nil
			}
			ops := NewProjector().ProjectEvent("oc-"+bot, eventcontract.Event{
				Kind: eventcontract.KindBlockCommitted, GatewayID: bot, SurfaceSessionID: surface, SourceMessageID: "om-source",
				Block: &render.Block{Kind: render.BlockAssistantMarkdown, Text: "**检查中**"},
			})
			if err := gateway.Apply(t.Context(), ops); err != nil {
				t.Fatal(err)
			}
			if gateway.messages["om-"+bot] != surface {
				t.Fatalf("message lost its surface ownership: %#v", gateway.messages)
			}
		})
	}
}
