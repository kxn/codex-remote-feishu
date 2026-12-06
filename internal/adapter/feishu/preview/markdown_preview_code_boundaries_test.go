package preview

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

func TestPreviewPreservesCodeLinksAcrossMarkdownContainers(t *testing.T) {
	cases := []string{
		"> ```md\n> [inside](docs/inside.md)\n> ```\n",
		"> ~~~md\n> [inside](docs/inside.md)\n> ~~~\n",
		"> - Child\n>   ~~~md\n>   [inside](docs/inside.md)\n>   ~~~\n",
		"```md\n```not-a-close\n[inside](docs/inside.md)\n```\n",
		"`start`` [inside](docs/inside.md) end`\n",
	}
	for _, code := range cases {
		t.Run(code, func(t *testing.T) {
			root := t.TempDir()
			writeMarkdownFile(t, filepath.Join(root, "docs", "inside.md"), "# inside\n")
			writeMarkdownFile(t, filepath.Join(root, "docs", "outside.md"), "# outside\n")
			api := newFakePreviewAPI()
			previewer := NewDriveMarkdownPreviewer(api, MarkdownPreviewConfig{ProcessCWD: root})
			result, err := previewer.RewriteFinalBlock(context.Background(), MarkdownPreviewRequest{
				SurfaceSessionID: "feishu:app-1:user:ou_user",
				ActorUserID:      "ou_user",
				WorkspaceRoot:    root,
				ThreadCWD:        root,
				Block: render.Block{
					Kind:  render.BlockAssistantMarkdown,
					Final: true,
					Text:  code + "\n[outside](docs/outside.md)",
				},
			})
			if err != nil {
				t.Fatalf("rewrite: %v", err)
			}
			if want := code + "\n[outside](https://preview/file-1)"; result.Block.Text != want {
				t.Fatalf("code content was rewritten or outside link was skipped: got %q, want %q", result.Block.Text, want)
			}
			if len(api.uploadFileCalls) != 1 || !strings.HasPrefix(api.uploadFileCalls[0].FileName, "outside--") {
				t.Fatalf("only the outside link should be published: %#v", api.uploadFileCalls)
			}
		})
	}
}
