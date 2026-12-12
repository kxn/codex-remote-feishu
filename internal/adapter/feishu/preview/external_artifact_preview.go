package preview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// ExternalBlobOpener opens an immutable external content stream (e.g. `exchange:<id>`)
// for on-demand preview rendering or zero-copy streaming download.
type ExternalBlobOpener func(ctx context.Context, externalRef string) (io.ReadCloser, error)

// SetExternalBlobOpener registers the opener used when preview records reference external blobs.
func (p *DriveMarkdownPreviewer) SetExternalBlobOpener(opener ExternalBlobOpener) {
	if p == nil {
		return
	}
	p.externalBlobOpener = opener
}

// PublishPreparedPreview publishes an already-prepared artifact (such as an Exchange object)
// via the standard Drive-upload-first (for Markdown) or WebPreview fallback pipeline.
func (p *DriveMarkdownPreviewer) PublishPreparedPreview(ctx context.Context, req FinalBlockPreviewRequest, artifact PreparedPreviewArtifact) (PreviewPublishResult, error) {
	if p == nil {
		return PreviewPublishResult{}, fmt.Errorf("previewer is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	principals := previewPrincipals(req.SurfaceSessionID, req.ChatID, req.ActorUserID)
	scopeKey := previewScopeKey(req.GatewayID, req.SurfaceSessionID, req.ChatID, req.ActorUserID)
	if strings.TrimSpace(scopeKey) == "" {
		return PreviewPublishResult{}, fmt.Errorf("preview scope key is empty")
	}

	if strings.TrimSpace(artifact.ContentHash) == "" && len(artifact.Bytes) > 0 {
		sum := sha256.Sum256(artifact.Bytes)
		artifact.ContentHash = hex.EncodeToString(sum[:])
	}
	if strings.TrimSpace(artifact.RendererKind) == "" {
		artifact.RendererKind = previewRendererKind(artifact.SourcePath, artifact.ArtifactKind, artifact.MIMEType)
	}

	deliveries := []PreviewDeliveryPlan{{
		Kind: PreviewDeliveryWebFileLink,
	}}
	if isDrivePreferredPreviewArtifactKind(artifact.ArtifactKind) && len(artifact.Bytes) > 0 && len(principals) > 0 {
		deliveries = append([]PreviewDeliveryPlan{{
			Kind: PreviewDeliveryDriveFileLink,
		}}, deliveries...)
	}

	plan := PreviewPlan{
		HandlerID:  "prepared_external_artifact",
		Artifact:   artifact,
		Deliveries: deliveries,
	}
	runtime := &previewRewriteRuntime{}
	pubRes, ok, err := p.publishPreviewPlan(ctx, req, PreviewReference{
		RawTarget: artifact.SourcePath,
	}, plan, scopeKey, principals, runtime)
	if runtime.dirty {
		p.stateMu.Lock()
		_ = p.saveStateLocked()
		p.stateMu.Unlock()
	}
	if err != nil {
		return PreviewPublishResult{}, err
	}
	if !ok || pubRes == nil || strings.TrimSpace(pubRes.URL) == "" {
		return PreviewPublishResult{}, fmt.Errorf("no preview publisher succeeded for %s", artifact.SourcePath)
	}
	return *pubRes, nil
}

func (p *DriveMarkdownPreviewer) loadExternalBlobBytesForPreview(ctx context.Context, externalRef string) ([]byte, error) {
	if p == nil || p.externalBlobOpener == nil {
		return nil, fmt.Errorf("external blob opener is not configured")
	}
	rc, err := p.externalBlobOpener(ctx, externalRef)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	limit := p.config.MaxFileBytes
	if limit <= 0 {
		limit = defaultPreviewMaxFileBytes
	}
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("external preview artifact exceeds %d bytes", limit)
	}
	return data, nil
}

func externalBlobNotFoundCopy(externalRef string) (title, notice, bodyHTML string) {
	if strings.HasPrefix(strings.TrimSpace(externalRef), "nodeblob:") {
		return "预览快照已过期或不存在",
			"对应远端节点上的预览快照已过期或已被清理。",
			"<p>如需再次查看，请在原会话重新生成或触发输出。</p>"
	}
	return "文件已过期或不存在",
		"对应的跨机交换对象已过期或已被清理。",
		"<p>请回到团队群查看最新交付，或让成员重新上传。</p>"
}

func (p *DriveMarkdownPreviewer) serveExternalBlobDownload(w http.ResponseWriter, r *http.Request, artifact *webPreviewArtifact) bool {
	if p == nil || p.externalBlobOpener == nil || artifact == nil {
		return false
	}
	record := artifact.Record
	rc, err := p.externalBlobOpener(r.Context(), record.ExternalBlobRef)
	if err != nil {
		if os.IsNotExist(err) {
			title, notice, bodyHTML := externalBlobNotFoundCopy(record.ExternalBlobRef)
			writeWebPreviewPage(w, webPreviewPage{
				Title:    title,
				Notice:   notice,
				BodyHTML: bodyHTML,
				Status:   http.StatusGone,
				Layout:   webPreviewLayoutMessage,
			})
			return true
		}
		if strings.HasPrefix(strings.TrimSpace(record.ExternalBlobRef), "nodeblob:") {
			writeWebPreviewPage(w, webPreviewPage{
				Title:    "远端节点暂不可达",
				Notice:   "远端节点当前离线或暂未响应，暂时无法读取该文件。",
				BodyHTML: "<p>请确认节点在线后刷新重试。</p>",
				Status:   http.StatusServiceUnavailable,
				Layout:   webPreviewLayoutMessage,
			})
			return true
		}
		writeWebPreviewPage(w, webPreviewPage{
			Title:    "下载暂不可用",
			Notice:   "读取跨机交换对象失败。",
			BodyHTML: "<p>请稍后重试。</p>",
			Status:   http.StatusInternalServerError,
			Layout:   webPreviewLayoutMessage,
		})
		return true
	}
	defer rc.Close()

	mediaType := strings.TrimSpace(record.MIMEType)
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	disposition := "attachment"
	if strings.TrimSpace(r.URL.Query().Get("inline")) == "1" && allowsInlinePreviewDownload(record.RendererKind) {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", formatPreviewContentDisposition(disposition, record.DisplayName))
	if record.SizeBytes > 0 {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", record.SizeBytes))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
	return true
}

func formatPreviewContentDisposition(disposition, displayName string) string {
	disp := strings.ToLower(strings.TrimSpace(disposition))
	if disp != "inline" {
		disp = "attachment"
	}
	name := sanitizePreviewDownloadName(displayName)
	asciiFallback := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	asciiFallback = strings.TrimSpace(asciiFallback)
	if asciiFallback == "" {
		asciiFallback = "preview.bin"
	}
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, disp, asciiFallback, url.PathEscape(name))
}
