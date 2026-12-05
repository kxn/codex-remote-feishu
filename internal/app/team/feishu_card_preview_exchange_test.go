package team

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
)

type recordingCardOutboxClient struct {
	ops []feishu.Operation
}

func (c *recordingCardOutboxClient) Apply(_ context.Context, operations []feishu.Operation) error {
	c.ops = append(c.ops, operations...)
	return nil
}

func TestRewriteExchangeLinksInCardModesAndAdjacentMerge(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	proj, err := store.CreateProject(ctx, Project{
		Name:   "proj-exch",
		ChatID: "oc_exch_card_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	client := &recordingCardOutboxClient{}
	sender := NewFeishuOutboxSender(client).ConfigureCardPreview(FeishuOutboxPreviewOptions{
		Store: store,
		ExchangePreviewResolver: func(_ context.Context, req ExchangePreviewResolveRequest) (ExchangePreviewResolveResult, error) {
			if req.ProjectID != proj.ID {
				t.Fatalf("expected projectID %q, got %q", proj.ID, req.ProjectID)
			}
			switch req.ExchangeURI {
			case "exchange://obj_py1":
				return ExchangePreviewResolveResult{
					URL:       "http://10.10.10.9:9512/g/abc/py1",
					Filename:  "report.py",
					SizeBytes: 1200,
					MimeType:  "text/plain; charset=utf-8",
					Kind:      "web",
				}, nil
			case "exchange://obj_md1":
				return ExchangePreviewResolveResult{
					URL:       "https://my.feishu.cn/file/MdToken123",
					Filename:  "summary.md",
					SizeBytes: 512,
					MimeType:  "text/markdown; charset=utf-8",
					Kind:      "drive",
				}, nil
			case "exchange://obj_tgz1":
				return ExchangePreviewResolveResult{
					URL:       "http://10.10.10.9:9512/g/abc/tgz1",
					Filename:  "sales-reporter-delivery.tar.gz",
					SizeBytes: 4925,
					MimeType:  "application/gzip",
					Kind:      "download",
				}, nil
			case "exchange://obj_exp1":
				return ExchangePreviewResolveResult{
					Filename: "old-log.txt",
					Expired:  true,
				}, nil
			case "exchange://obj_forb1":
				return ExchangePreviewResolveResult{
					Forbidden: true,
				}, nil
			default:
				return ExchangePreviewResolveResult{Missing: true}, nil
			}
		},
	})

	body := strings.Join([]string{
		"产物列表：",
		"• report.py：exchange://obj_py1",
		"• `summary.md`：`exchange://obj_md1`",
		"• **最终交付包**：exchange://obj_tgz1",
		"• [查看脚本](exchange://obj_py1)",
		"• [exchange://obj_md1](exchange://obj_md1)",
		"• `old-log.txt`：exchange://obj_exp1",
		"• forbidden: exchange://obj_forb1",
		"• 命令保留：`teamctl exchange get exchange://obj_tgz1 --out .`",
		"```sh",
		"teamctl exchange get exchange://obj_py1",
		"```",
	}, "\n")
	rawPayload, _ := json.Marshal(map[string]any{
		"title": "交付汇总",
		"body":  body,
	})
	cardItem := OutboxItem{
		ID:          "out_card_1",
		GatewayID:   "gw-lead",
		ChatID:      proj.ChatID,
		MsgKind:     OutboxKindCard,
		PayloadJSON: string(rawPayload),
	}
	if _, _, err := sender.Send(ctx, cardItem); err != nil {
		t.Fatalf("send card failed: %v", err)
	}
	if len(client.ops) != 1 || client.ops[0].Kind != feishu.OperationSendCard {
		t.Fatalf("unexpected ops: %+v", client.ops)
	}
	got := client.ops[0].CardBody

	// Duplicate prefix merged cleanly without `report.py：[report.py](...)`.
	if !strings.Contains(got, "• [report.py](http://10.10.10.9:9512/g/abc/py1)") {
		t.Fatalf("expected merged report.py link, got:\n%s", got)
	}
	if strings.Contains(got, "report.py：[report.py]") {
		t.Fatalf("duplicate prefix was NOT merged:\n%s", got)
	}
	// Backticked duplicate prefix + backticked exchange URI also merged cleanly.
	if !strings.Contains(got, "• [summary.md](https://my.feishu.cn/file/MdToken123)") {
		t.Fatalf("expected merged summary.md link, got:\n%s", got)
	}
	// Non-matching bold prefix preserved, download label includes human size.
	if !strings.Contains(got, "• **最终交付包**：[sales-reporter-delivery.tar.gz (4.8 KB)](http://10.10.10.9:9512/g/abc/tgz1)") {
		t.Fatalf("expected sized archive link, got:\n%s", got)
	}
	// Explicit custom markdown label preserved, raw hash label replaced with filename.
	if !strings.Contains(got, "• [查看脚本](http://10.10.10.9:9512/g/abc/py1)") {
		t.Fatalf("expected custom label link preserved, got:\n%s", got)
	}
	if !strings.Contains(got, "• [summary.md](https://my.feishu.cn/file/MdToken123)") {
		t.Fatalf("expected raw hash markdown label replaced with filename, got:\n%s", got)
	}
	// Expired item shows readable expired notice; forbidden stays untouched.
	if !strings.Contains(got, "`old-log.txt（已过期）`") {
		t.Fatalf("expected expired label, got:\n%s", got)
	}
	if !strings.Contains(got, "exchange://obj_forb1") {
		t.Fatalf("expected forbidden URI left untouched, got:\n%s", got)
	}
	// Commands in inline backticks and fenced code blocks stay completely untouched.
	if !strings.Contains(got, "`teamctl exchange get exchange://obj_tgz1 --out .`") {
		t.Fatalf("expected inline command left untouched, got:\n%s", got)
	}
	if !strings.Contains(got, "teamctl exchange get exchange://obj_py1") {
		t.Fatalf("expected fenced command left untouched, got:\n%s", got)
	}

	// Plain text outbox messages must NOT be rewritten.
	textItem := OutboxItem{
		ID:          "out_text_1",
		GatewayID:   "gw-lead",
		ChatID:      proj.ChatID,
		MsgKind:     OutboxKindText,
		PayloadJSON: `{"text":"纯文本不改写 exchange://obj_py1"}`,
	}
	if _, _, err := sender.Send(ctx, textItem); err != nil {
		t.Fatalf("send text failed: %v", err)
	}
	if len(client.ops) != 2 || client.ops[1].Kind != feishu.OperationSendText || client.ops[1].Text != "纯文本不改写 exchange://obj_py1" {
		t.Fatalf("expected plain text message untouched, got: %+v", client.ops[1])
	}
}
