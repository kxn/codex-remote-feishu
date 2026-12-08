package preview

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

func testFileURI(path string) string {
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	return "file://" + slash
}

func TestDriveMarkdownPreviewerRewritesFileURILinksAndKeepsDirectoriesClean(t *testing.T) {
	root := t.TempDir()
	pskPath := writePreviewFile(t, filepath.Join(root, "pkg", "pskutils", "psk_utils.go"), "package pskutils\n")
	webPath := writePreviewFile(t, filepath.Join(root, "remote", "web_server.go"), "package remote\n")
	toolsDir := filepath.Join(root, "tools")
	if err := os.MkdirAll(toolsDir, 0o755); err != nil {
		t.Fatalf("mkdir tools: %v", err)
	}

	api := newFakePreviewAPI()
	previewer := NewDriveMarkdownPreviewer(api, MarkdownPreviewConfig{
		ProcessCWD: root,
		CacheDir:   filepath.Join(root, "preview-cache"),
	})
	previewer.SetWebPreviewPublisher(&fakeWebPreviewPublisher{baseURL: "https://preview.example/g/shared/?t=token"})

	toolsURI := testFileURI(toolsDir)
	raw := "保持 [`tools/`](" + toolsURI + ") 原样；通过 [`psk_utils.go`](" + testFileURI(pskPath) + ") 与远端 [`web_server.go`](" + testFileURI(webPath) + ") 校验。"
	result, err := previewer.RewriteFinalBlock(context.Background(), MarkdownPreviewRequest{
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
		t.Fatalf("rewrite returned error: %v", err)
	}
	got := result.Block.Text
	if !strings.Contains(got, "[psk_utils.go](https://preview.example/g/shared/") {
		t.Fatalf("expected unwrapped clickable preview link for psk_utils.go, got %q", got)
	}
	if !strings.Contains(got, "[web_server.go](https://preview.example/g/shared/") {
		t.Fatalf("expected unwrapped clickable preview link for web_server.go, got %q", got)
	}
	if !strings.Contains(got, "[`tools/`]("+toolsURI+")") {
		t.Fatalf("expected unresolved directory file:// link to stay intact for final sanitization, got %q", got)
	}
	if strings.Contains(got, "file:[") {
		t.Fatalf("must never split after file: into nested markdown link, got %q", got)
	}
	if len(api.uploadFileCalls) != 0 {
		t.Fatalf("expected code files to use web preview without drive upload, got %#v", api.uploadFileCalls)
	}
}

func TestDriveMarkdownPreviewerRewritesFileURIWithRangeURLEncodingLocalhostAndBare(t *testing.T) {
	root := t.TempDir()
	docPath := writePreviewFile(t, filepath.Join(root, "docs", "My Doc.md"), "# Doc\n")
	dnsPath := writePreviewFile(t, filepath.Join(root, "internal", "app", "dns.go"), "package app\n")

	api := newFakePreviewAPI()
	previewer := NewDriveMarkdownPreviewer(api, MarkdownPreviewConfig{
		ProcessCWD: root,
		CacheDir:   filepath.Join(root, "preview-cache"),
	})
	previewer.SetWebPreviewPublisher(&fakeWebPreviewPublisher{baseURL: "https://preview.example/g/shared/?t=token"})

	docURI := strings.ReplaceAll(testFileURI(docPath), "My Doc.md", "My%20Doc.md")
	docURI = strings.Replace(docURI, "file:///", "file://localhost/", 1) + "#L10-L20"
	dnsURI := testFileURI(dnsPath)

	raw := "查看 [`My Doc.md`](" + docURI + ")，参考 " + dnsURI + "，以及 [`dns.go`](" + dnsPath + ")。"
	result, err := previewer.RewriteFinalBlock(context.Background(), MarkdownPreviewRequest{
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
		t.Fatalf("rewrite returned error: %v", err)
	}
	got := result.Block.Text
	if !strings.Contains(got, "[My Doc.md](https://preview/file-1)") {
		t.Fatalf("expected Drive preview link with unwrapped label for My Doc.md, got %q", got)
	}
	if !strings.Contains(got, "["+filepath.ToSlash(dnsPath)+"](https://preview.example/g/shared/") {
		t.Fatalf("expected bare file:// URI display to strip file:// scheme, got %q", got)
	}
	if !strings.Contains(got, "[dns.go](https://preview.example/g/shared/") {
		t.Fatalf("expected plain local path with backticked label to unwrap label, got %q", got)
	}
	if strings.Contains(got, "file://") {
		t.Fatalf("expected all resolved file:// URIs to be rewritten, got %q", got)
	}
}

func TestDriveMarkdownPreviewerPreservesNonFileURLSchemesWithoutSchemeSplit(t *testing.T) {
	root := t.TempDir()
	dnsPath := writePreviewFile(t, filepath.Join(root, "internal", "app", "dns.go"), "package app\n")

	api := newFakePreviewAPI()
	previewer := NewDriveMarkdownPreviewer(api, MarkdownPreviewConfig{
		ProcessCWD: root,
		CacheDir:   filepath.Join(root, "preview-cache"),
	})
	previewer.SetWebPreviewPublisher(&fakeWebPreviewPublisher{baseURL: "https://preview.example/g/shared/?t=token"})

	slashPath := filepath.ToSlash(dnsPath)
	raw := "请勿拆分 [ide](vscode://file" + slashPath + ")、custom:///" + strings.TrimPrefix(slashPath, "/") + " 或 http://localhost" + slashPath + "。"
	result, err := previewer.RewriteFinalBlock(context.Background(), MarkdownPreviewRequest{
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
		t.Fatalf("rewrite returned error: %v", err)
	}
	if result.Block.Text != raw {
		t.Fatalf("expected non-file URL schemes to stay untouched, got %q, want %q", result.Block.Text, raw)
	}
}
