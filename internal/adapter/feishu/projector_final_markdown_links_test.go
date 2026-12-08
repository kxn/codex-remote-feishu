package feishu

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/cardkit"
	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/markdown"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

func TestProjectFinalAssistantBlockPreservesExplicitRemoteMarkdownLinks(t *testing.T) {
	projector := NewProjector()
	ops := projector.ProjectEvent("chat-1", eventcontract.Event{
		Kind:            eventcontract.KindBlockCommitted,
		SourceMessageID: "msg-remote-link",
		Block: &render.Block{
			Kind:        render.BlockAssistantMarkdown,
			Text:        "查看 [issue 227](https://github.com/kxn/codex-remote-feishu/issues/227)。",
			ThreadID:    "thread-1",
			ThreadTitle: "droid · 修复登录流程",
			ThemeKey:    "thread-1",
			Final:       true,
		},
	})
	if len(ops) != 1 || ops[0].Kind != OperationSendCard {
		t.Fatalf("unexpected ops: %#v", ops)
	}
	want := "查看 [issue 227](https://github.com/kxn/codex-remote-feishu/issues/227)。"
	if ops[0].CardBody != want {
		t.Fatalf("unexpected final markdown body: %#v", ops[0])
	}
	elements := renderedMarkdownElementContents(t, ops[0])
	if len(elements) == 0 || elements[0] != want {
		t.Fatalf("unexpected rendered markdown elements: %#v", elements)
	}
}

func TestProjectFinalAssistantBlockNeutralizesUnsupportedLocalMarkdownLinks(t *testing.T) {
	projector := NewProjector()
	ops := projector.ProjectEvent("chat-1", eventcontract.Event{
		Kind:            eventcontract.KindBlockCommitted,
		SourceMessageID: "msg-local-link",
		Block: &render.Block{
			Kind:        render.BlockAssistantMarkdown,
			Text:        "先看 [Guide](./docs/guide.md:12)，再看 [RFC](https://example.com/rfc)。",
			ThreadID:    "thread-1",
			ThreadTitle: "droid · 修复登录流程",
			ThemeKey:    "thread-1",
			Final:       true,
		},
	})
	if len(ops) != 1 || ops[0].Kind != OperationSendCard {
		t.Fatalf("unexpected ops: %#v", ops)
	}
	want := "先看 Guide (`./docs/guide.md:12`)，再看 [RFC](https://example.com/rfc)。"
	if ops[0].CardBody != want {
		t.Fatalf("unexpected final markdown body: %#v", ops[0])
	}
	if ops[0].FinalSourceBody() != "先看 [Guide](./docs/guide.md:12)，再看 [RFC](https://example.com/rfc)。" {
		t.Fatalf("expected final source body to retain pre-render markdown, got %#v", ops[0])
	}
	elements := renderedMarkdownElementContents(t, ops[0])
	if len(elements) == 0 || elements[0] != want {
		t.Fatalf("unexpected rendered markdown elements: %#v", elements)
	}
}

func TestProjectFinalAssistantBlockSkipsCodeWhenNormalizingLocalLinks(t *testing.T) {
	projector := NewProjector()
	ops := projector.ProjectEvent("chat-1", eventcontract.Event{
		Kind:            eventcontract.KindBlockCommitted,
		SourceMessageID: "msg-code-link",
		Block: &render.Block{
			Kind: render.BlockAssistantMarkdown,
			Text: "外部 [Guide](./docs/guide.md:12)\n\n" +
				"inline `[Inline](./docs/inline.md:3)`\n\n" +
				"```md\n[Keep](./docs/keep.md:8)\n```\n\n" +
				"最后 [RFC](https://example.com/rfc)。",
			ThreadID:    "thread-1",
			ThreadTitle: "droid · 修复登录流程",
			ThemeKey:    "thread-1",
			Final:       true,
		},
	})
	if len(ops) != 1 || ops[0].Kind != OperationSendCard {
		t.Fatalf("unexpected ops: %#v", ops)
	}
	want := "外部 Guide (`./docs/guide.md:12`)\n\n" +
		"inline `[Inline](./docs/inline.md:3)`\n\n" +
		"```md\n[Keep](./docs/keep.md:8)\n```\n\n" +
		"最后 [RFC](https://example.com/rfc)。"
	if ops[0].CardBody != want {
		t.Fatalf("unexpected final markdown body: %#v", ops[0])
	}
	elements := renderedMarkdownElementContents(t, ops[0])
	if len(elements) == 0 || elements[0] != want {
		t.Fatalf("unexpected rendered markdown elements: %#v", elements)
	}
}

func TestProjectFinalAssistantBlockConvertsOverflowTablesToFencedText(t *testing.T) {
	projector := NewProjector()
	blocks := make([]string, 0, finalCardMarkdownTableLimit+1)
	for i := 1; i <= finalCardMarkdownTableLimit+1; i++ {
		blocks = append(blocks, testFinalMarkdownTableBlock(i))
	}
	text := strings.Join(blocks, "\n\n")
	ops := projector.ProjectEvent("chat-1", eventcontract.Event{
		Kind:            eventcontract.KindBlockCommitted,
		SourceMessageID: "msg-table-overflow",
		Block: &render.Block{
			Kind:        render.BlockAssistantMarkdown,
			Text:        text,
			ThreadID:    "thread-1",
			ThreadTitle: "droid · 修复登录流程",
			ThemeKey:    "thread-1",
			Final:       true,
		},
	})
	if len(ops) != 1 || ops[0].Kind != OperationSendCard {
		t.Fatalf("unexpected ops: %#v", ops)
	}
	source := ops[0].FinalSourceBody()
	if !strings.Contains(source, testFinalMarkdownTableBlock(finalCardMarkdownTableLimit)) {
		t.Fatalf("expected last in-budget table to stay raw, got %#v", source)
	}
	wantOverflow := "```text\n" + testFinalMarkdownTableBlock(finalCardMarkdownTableLimit+1) + "\n```"
	if !strings.Contains(source, wantOverflow) {
		t.Fatalf("expected overflow table to be rewritten as fenced text, got %#v", source)
	}
	if ops[0].CardBody != source {
		t.Fatalf("expected rendered body to match normalized source when no links are present, got source=%q body=%q", source, ops[0].CardBody)
	}
}

func TestProjectFinalAssistantBlockSkipsFencedTablesWhenBudgeting(t *testing.T) {
	projector := NewProjector()
	blocks := make([]string, 0, finalCardMarkdownTableLimit+2)
	for i := 1; i <= finalCardMarkdownTableLimit; i++ {
		blocks = append(blocks, testFinalMarkdownTableBlock(i))
	}
	blocks = append(blocks, "```md\n| keep | raw |\n| --- | --- |\n| inside | fence |\n```")
	blocks = append(blocks, testFinalMarkdownTableBlock(finalCardMarkdownTableLimit+1))
	text := strings.Join(blocks, "\n\n")
	ops := projector.ProjectEvent("chat-1", eventcontract.Event{
		Kind:            eventcontract.KindBlockCommitted,
		SourceMessageID: "msg-table-fence",
		Block: &render.Block{
			Kind:        render.BlockAssistantMarkdown,
			Text:        text,
			ThreadID:    "thread-1",
			ThreadTitle: "droid · 修复登录流程",
			ThemeKey:    "thread-1",
			Final:       true,
		},
	})
	if len(ops) != 1 || ops[0].Kind != OperationSendCard {
		t.Fatalf("unexpected ops: %#v", ops)
	}
	source := ops[0].FinalSourceBody()
	if !strings.Contains(source, "```md\n| keep | raw |\n| --- | --- |\n| inside | fence |\n```") {
		t.Fatalf("expected original fenced table block to stay untouched, got %#v", source)
	}
	if !strings.Contains(source, testFinalMarkdownTableBlock(finalCardMarkdownTableLimit)) {
		t.Fatalf("expected in-budget raw table before fenced block to stay raw, got %#v", source)
	}
	wantOverflow := "```text\n" + testFinalMarkdownTableBlock(finalCardMarkdownTableLimit+1) + "\n```"
	if !strings.Contains(source, wantOverflow) {
		t.Fatalf("expected only post-budget raw table to be rewritten, got %#v", source)
	}
}

func testFinalMarkdownTableBlock(index int) string {
	return fmt.Sprintf("| h%d | v%d |\n| --- | --- |\n| r%d | c%d |", index, index, index, index)
}

func renderedMarkdownElementContents(t *testing.T, operation Operation) []string {
	t.Helper()
	payload := renderOperationCard(operation, operation.effectiveCardEnvelope())
	assertRenderedCardPayloadBasicInvariants(t, payload)
	body, _ := payload["body"].(map[string]any)
	elements, _ := body["elements"].([]map[string]any)
	values := make([]string, 0, len(elements))
	for _, element := range elements {
		if cardkit.StringValue(element["tag"]) != "markdown" {
			continue
		}
		values = append(values, cardkit.StringValue(element["content"]))
	}
	return values
}

func TestFormatFinalCardMarkdownSanitizesPreviewImageURLsAndExchangeLinks(t *testing.T) {
	in := "图片: ![preview](http://10.10.10.9:9512/g/grant/item?t=tok) 与合法 key: ![ok](img_v3_02ad_123) 与大文件: [bigfile](exchange://obj_b05ce5faa5d1d152) 与本地图: ![local](./e2e.png)"
	got := FormatFinalCardMarkdown(in)
	if strings.Contains(got, "![preview](http://") {
		t.Fatalf("expected HTTP preview image syntax to be stripped of leading !, got %q", got)
	}
	if !strings.Contains(got, "[preview](http://10.10.10.9:9512/g/grant/item?t=tok)") {
		t.Fatalf("expected clickable web link for preview image, got %q", got)
	}
	if !strings.Contains(got, "![ok](img_v3_02ad_123)") {
		t.Fatalf("expected real img_v3 key to remain intact, got %q", got)
	}
	if strings.Contains(got, "](exchange://") || !strings.Contains(got, "bigfile (`exchange://obj_b05ce5faa5d1d152`)") {
		t.Fatalf("expected exchange:// link to be neutralized cleanly, got %q", got)
	}
	if !strings.Contains(got, "local (`./e2e.png`)") {
		t.Fatalf("expected unresolved local image syntax to be neutralized without !, got %q", got)
	}
}

func TestFormatFinalCardMarkdownStripsFileURIAndNormalizesBacktickLabels(t *testing.T) {
	in := strings.Join([]string{
		"目录 [`tools/`](file:///workspace/tools) 与同路径 [`/workspace/tools`](file:///workspace/tools)。",
		"链接 [`psk_utils.go`](http://10.10.10.9:9512/g/grant/item?t=tok) 与图片 ![`shot.png`](https://example.com/a.png)。",
		"裸路径位于 file:///workspace/tools。括号中 (file:///workspace/tools) 也应清理。",
		"行内代码 `file:///workspace/keep` 保持不变。",
		"```sh\necho file:///workspace/keep\n```",
	}, "\n\n")

	got := FormatFinalCardMarkdown(in)
	if strings.Contains(got, "目录 [`tools/`]") || !strings.Contains(got, "目录 `tools/` (`/workspace/tools`)") {
		t.Fatalf("expected directory file:// link to neutralize without file://, got %q", got)
	}
	if !strings.Contains(got, "与同路径 `/workspace/tools`。") {
		t.Fatalf("expected same-path backticked label not to duplicate path, got %q", got)
	}
	if !strings.Contains(got, "[psk_utils.go](http://10.10.10.9:9512/g/grant/item?t=tok)") {
		t.Fatalf("expected backtick-wrapped HTTP link label to unwrap for clickable rendering, got %q", got)
	}
	if !strings.Contains(got, "[shot.png](https://example.com/a.png)") {
		t.Fatalf("expected image fallback to unwrap backtick-wrapped label, got %q", got)
	}
	if !strings.Contains(got, "裸路径位于 `/workspace/tools`。") {
		t.Fatalf("expected bare file:// URI to render as code path without file://, got %q", got)
	}
	if !strings.Contains(got, "括号中 (`/workspace/tools`) 也应清理。") {
		t.Fatalf("expected parenthesized bare file:// URI to keep surrounding parens, got %q", got)
	}
	if !strings.Contains(got, "行内代码 `file:///workspace/keep` 保持不变。") {
		t.Fatalf("expected inline code span file:// to stay untouched, got %q", got)
	}
	if !strings.Contains(got, "```sh\necho file:///workspace/keep\n```") {
		t.Fatalf("expected fenced code file:// to stay untouched, got %q", got)
	}

	projector := NewProjector()
	ops := projector.ProjectEvent("chat-1", eventcontract.Event{
		Kind:            eventcontract.KindBlockCommitted,
		SourceMessageID: "msg-file-uri-sanitize",
		Block: &render.Block{
			Kind:        render.BlockAssistantMarkdown,
			Text:        "检查 [`tools/`](file:///workspace/tools) 与 [`psk_utils.go`](https://example.com/p)。",
			ThreadID:    "thread-1",
			ThreadTitle: "codex · 单聊测试",
			ThemeKey:    "thread-1",
			Final:       true,
		},
	})
	if len(ops) != 1 || ops[0].Kind != OperationSendCard {
		t.Fatalf("unexpected ops: %#v", ops)
	}
	if ops[0].CardBody != "检查 `tools/` (`/workspace/tools`) 与 [psk_utils.go](https://example.com/p)。" {
		t.Fatalf("unexpected projected card body: %q", ops[0].CardBody)
	}
}

type testWebPreviewPublisherStub struct {
	baseURL string
}

func (s testWebPreviewPublisherStub) IssueScopePrefix(_ context.Context, _ preview.WebPreviewGrantRequest) (string, error) {
	return s.baseURL, nil
}

func TestPreviewRewriteAndFormatFinalCardMarkdownEndToEndScreenshotScenario(t *testing.T) {
	root := t.TempDir()
	pskPath := filepath.Join(root, "pkg", "pskutils", "psk_utils.go")
	webPath := filepath.Join(root, "remote", "web_server.go")
	dnsPath := filepath.Join(root, "internal", "app", "dns.go")
	toolsDir := filepath.Join(root, "tools")
	for _, p := range []string{pskPath, webPath, dnsPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir parent: %v", err)
		}
		if err := os.WriteFile(p, []byte("package demo\n"), 0o644); err != nil {
			t.Fatalf("write file: %v", err)
		}
	}
	if err := os.MkdirAll(toolsDir, 0o755); err != nil {
		t.Fatalf("mkdir tools: %v", err)
	}

	fileURI := func(p string) string {
		slash := filepath.ToSlash(p)
		if !strings.HasPrefix(slash, "/") {
			slash = "/" + slash
		}
		return "file://" + slash
	}

	previewer := preview.NewDriveMarkdownPreviewer(nil, preview.MarkdownPreviewConfig{
		ProcessCWD: root,
		CacheDir:   filepath.Join(root, "preview-cache"),
	})
	previewer.SetWebPreviewPublisher(testWebPreviewPublisherStub{
		baseURL: "http://10.10.10.9:9512/g/tZE3h29Zt9Z779DPc1mc_2MC/?t=LHkZuUws9K5R1d5KyDuG49UxPDUHvXQq",
	})

	raw := fmt.Sprintf(
		"保持 [`tools/`](%s) 原样；通过 [`psk_utils.go`](%s) 生成签名，并在远端 [`web_server.go`](%s) 与本地 [`dns.go`](%s) 校验。",
		fileURI(toolsDir), fileURI(pskPath), fileURI(webPath), fileURI(dnsPath),
	)
	rewritten, err := previewer.RewriteFinalBlock(context.Background(), preview.FinalBlockPreviewRequest{
		SurfaceSessionID: "feishu:app-1:user:ou_user",
		ActorUserID:      "ou_user",
		WorkspaceRoot:    root,
		ThreadCWD:        root,
		Block: render.Block{
			Kind:  render.BlockAssistantMarkdown,
			Final: true,
			Text:  raw,
		},
	})
	if err != nil {
		t.Fatalf("RewriteFinalBlock error: %v", err)
	}

	finalBody := FormatFinalCardMarkdown(rewritten.Block.Text)
	if strings.Contains(finalBody, "file://") || strings.Contains(finalBody, "file:") {
		t.Fatalf("expected zero file:// leakage in final card body, got %q", finalBody)
	}
	wantTools := fmt.Sprintf("`tools/` (`%s`)", filepath.ToSlash(toolsDir))
	if !strings.Contains(finalBody, wantTools) {
		t.Fatalf("expected neutralized tools dir %q in %q", wantTools, finalBody)
	}
	for _, name := range []string{"psk_utils.go", "web_server.go", "dns.go"} {
		if !strings.Contains(finalBody, "["+name+"](http://10.10.10.9:9512/g/tZE3h29Zt9Z779DPc1mc_2MC/") {
			t.Fatalf("expected clickable unwrapped link for %s in %q", name, finalBody)
		}
		if strings.Contains(finalBody, "[`"+name+"`]") {
			t.Fatalf("expected no backticks inside clickable link label for %s in %q", name, finalBody)
		}
	}
}

func TestSplitFinalCardMarkdownPreservesFencedCodeBlocksWithBlankLines(t *testing.T) {
	var codeBuf strings.Builder
	codeBuf.WriteString("```go\n")
	for i := 0; i < 1200; i++ {
		fmt.Fprintf(&codeBuf, "func step%d() int {\n\treturn %d\n}\n\n", i, i)
	}
	codeBuf.WriteString("```\n")

	var tableBuf strings.Builder
	for i := 1; i <= finalCardMarkdownTableLimit+1; i++ {
		tableBuf.WriteString(testFinalMarkdownTableBlock(i))
		tableBuf.WriteString("\n\n")
	}

	raw := "前言说明。\n\n" + codeBuf.String() + "\n" + tableBuf.String() + "结尾总结。"
	chunks := SplitFinalCardMarkdown(raw, "角色总结", "final")
	if len(chunks) < 2 {
		t.Fatalf("expected >30KB body to split into >= 2 chunks, got %d", len(chunks))
	}
	joined := strings.Join(chunks, "\n")
	if !strings.Contains(joined, "```text\n"+testFinalMarkdownTableBlock(finalCardMarkdownTableLimit+1)+"\n```") {
		t.Fatalf("expected overflow table converted to fenced text block across split chunks")
	}
	for idx, chunk := range chunks {
		segs := markdown.SplitFenceSegments(chunk)
		for _, seg := range segs {
			if !seg.Fenced {
				continue
			}
			lines := strings.Split(strings.TrimRight(seg.Text, "\n"), "\n")
			if len(lines) < 2 {
				t.Fatalf("chunk %d has malformed fenced block: %q", idx, seg.Text)
			}
			if _, _, ok := markdown.FenceMarker(lines[0]); !ok {
				t.Fatalf("chunk %d fenced block missing opening marker: %q", idx, lines[0])
			}
			if _, _, ok := markdown.FenceMarker(lines[len(lines)-1]); !ok {
				t.Fatalf("chunk %d has unclosed fenced block split mid-fence", idx)
			}
		}
	}
}
