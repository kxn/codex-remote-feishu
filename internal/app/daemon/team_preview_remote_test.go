package daemon

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu"
	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/render"
)

type fakePreviewNodeProvider struct {
	team.NodeProvider
	fetchFn func(ctx context.Context, req *team.PreviewFetchRequest) (*team.PreviewFetchResult, error)
}

func (f *fakePreviewNodeProvider) FetchPreviewRefs(ctx context.Context, req *team.PreviewFetchRequest) (*team.PreviewFetchResult, error) {
	return f.fetchFn(ctx, req)
}

type daemonTestWebPreviewPublisher struct {
	baseURL string
}

func (p daemonTestWebPreviewPublisher) IssueScopePrefix(_ context.Context, _ preview.WebPreviewGrantRequest) (string, error) {
	return p.baseURL, nil
}

func TestExtractPreviewCandidateRefsSupportsFileURIAndBacktickLabels(t *testing.T) {
	body := strings.Join([]string{
		"检查 [`psk_utils.go`](file:///workspace/repo/pkg/psk_utils.go#L10-L20) 与 [`My Doc.md`](file://localhost/workspace/repo/docs/My%20Doc.md)。",
		"裸引用 file:///workspace/repo/a.go:42，目录 [`tools/`](file:///workspace/repo/tools) 应跳过。",
		"```go\n// file:///workspace/repo/ignored.go\n```",
	}, "\n\n")

	refs := ExtractPreviewCandidateRefs(body, nil)
	got := map[string]bool{}
	for _, ref := range refs {
		got[ref.Path] = true
		if strings.Contains(ref.Path, "file://") {
			t.Fatalf("expected decoded path without file:// scheme, got %q", ref.Path)
		}
	}
	for _, want := range []string{
		"/workspace/repo/pkg/psk_utils.go",
		"/workspace/repo/docs/My Doc.md",
		"/workspace/repo/a.go",
	} {
		if !got[want] {
			t.Fatalf("expected ref %q in %#v", want, refs)
		}
	}
	for _, unwanted := range []string{
		"/workspace/repo/tools",
		"/workspace/repo/ignored.go",
	} {
		if got[unwanted] {
			t.Fatalf("did not expect %q in %#v", unwanted, refs)
		}
	}
}

func TestStageRemotePreviewRewritesFileURITargetsCleanly(t *testing.T) {
	var seenReq *team.PreviewFetchRequest
	provider := &fakePreviewNodeProvider{
		fetchFn: func(_ context.Context, req *team.PreviewFetchRequest) (*team.PreviewFetchResult, error) {
			seenReq = req
			return &team.PreviewFetchResult{
				Items: []team.PreviewFetchItem{
					{
						Path:          "/workspace/repo/pkg/psk_utils.go",
						Status:        "ok",
						ContentBase64: base64.StdEncoding.EncodeToString([]byte("package pskutils\n")),
					},
					{
						Path:          "/workspace/repo/docs/My Doc.md",
						Status:        "ok",
						ContentBase64: base64.StdEncoding.EncodeToString([]byte("# Doc\n")),
					},
					{
						Path:       "/workspace/repo/dist/big.bin",
						Status:     "too_large",
						SizeBytes:  12 << 20,
						ExchangeID: "obj_big_1",
					},
				},
			}, nil
		},
	}

	raw := strings.Join([]string{
		"文件 [`psk_utils.go`](file:///workspace/repo/pkg/psk_utils.go#L10-L20)、[`My Doc.md`](file:///workspace/repo/docs/My%20Doc.md)",
		"大文件 [`big.bin`](file:///workspace/repo/dist/big.bin#L1-L2)",
		"目录 [`tools/`](file:///workspace/repo/tools)",
	}, "\n\n")

	stagedDir, stagedBody, cleanup, err := StageRemotePreview(context.Background(), "edge-1", "/workspace/repo", raw, nil, provider)
	if err != nil {
		t.Fatalf("StageRemotePreview error: %v", err)
	}
	defer cleanup()

	if seenReq == nil || len(seenReq.Refs) == 0 {
		t.Fatalf("expected FetchPreviewRefs call, got %#v", seenReq)
	}
	for _, ref := range seenReq.Refs {
		if strings.Contains(ref.Path, "file://") {
			t.Fatalf("remote node must receive decoded local path, got %q", ref.Path)
		}
	}
	if !strings.Contains(stagedBody, "[`psk_utils.go`](./pkg/psk_utils.go#L10-L20)") {
		t.Fatalf("expected staged relative path preserving #L10-L20, got %q", stagedBody)
	}
	if !strings.Contains(stagedBody, "[`My Doc.md`](./docs/My Doc.md)") {
		t.Fatalf("expected decoded staged path for My Doc.md, got %q", stagedBody)
	}
	if !strings.Contains(stagedBody, "`big.bin` (`exchange://obj_big_1 (big.bin, 12.0 MB)`)") {
		t.Fatalf("expected too_large file:// link rewritten to exchange notice, got %q", stagedBody)
	}
	if strings.Contains(stagedBody, "file://./") {
		t.Fatalf("must not corrupt file:// URI into file://./..., got %q", stagedBody)
	}

	previewer := preview.NewDriveMarkdownPreviewer(nil, preview.MarkdownPreviewConfig{
		ProcessCWD: stagedDir,
		CacheDir:   t.TempDir(),
	})
	previewer.SetWebPreviewPublisher(daemonTestWebPreviewPublisher{
		baseURL: "http://10.10.10.9:9512/g/shared/?t=tok",
	})
	rewritten, err := previewer.RewriteFinalBlock(context.Background(), preview.FinalBlockPreviewRequest{
		SurfaceSessionID: "feishu:app-1:user:ou_user",
		ActorUserID:      "ou_user",
		WorkspaceRoot:    stagedDir,
		ThreadCWD:        stagedDir,
		ExtraRoots:       []string{stagedDir},
		Block: render.Block{
			Kind:  render.BlockAssistantMarkdown,
			Final: true,
			Text:  stagedBody,
		},
	})
	if err != nil {
		t.Fatalf("RewriteFinalBlock error: %v", err)
	}
	finalBody := feishu.FormatFinalCardMarkdown(rewritten.Block.Text)
	if strings.Contains(finalBody, "file://") {
		t.Fatalf("expected zero file:// leakage after FormatFinalCardMarkdown, got %q", finalBody)
	}
	if !strings.Contains(finalBody, "[psk_utils.go](http://10.10.10.9:9512/g/shared/") {
		t.Fatalf("expected clickable preview link for psk_utils.go, got %q", finalBody)
	}
	if !strings.Contains(finalBody, "`tools/` (`/workspace/repo/tools`)") {
		t.Fatalf("expected neutralized tools dir without file://, got %q", finalBody)
	}
}
