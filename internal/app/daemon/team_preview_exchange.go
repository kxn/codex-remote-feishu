package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/app/exchange"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

const (
	exchangePreviewMaxRenderBytes int64 = 10 << 20
	exchangePreviewLinkMinTTL           = 24 * time.Hour
)

func (a *App) configureExternalBlobOpener(previewer previewpkg.FinalBlockPreviewService) {
	if a == nil || previewer == nil {
		return
	}
	if configurable, ok := previewer.(interface {
		SetExternalBlobOpener(previewpkg.ExternalBlobOpener)
	}); ok {
		configurable.SetExternalBlobOpener(a.makeExchangeExternalBlobOpener())
	}
}

func (a *App) makeExchangeExternalBlobOpener() previewpkg.ExternalBlobOpener {
	return func(ctx context.Context, externalRef string) (io.ReadCloser, error) {
		trimmed := strings.TrimSpace(externalRef)
		if nodeID, blobHash, isNodeBlob := parseRemoteNodeBlobRef(trimmed); isNodeBlob {
			if a == nil {
				return nil, os.ErrNotExist
			}
			return a.openRemoteNodePreviewBlob(ctx, nodeID, blobHash)
		}
		if !strings.HasPrefix(trimmed, "exchange:") {
			return nil, os.ErrNotExist
		}
		objID := strings.TrimSpace(strings.TrimPrefix(trimmed, "exchange:"))
		if objID == "" || a == nil {
			return nil, os.ErrNotExist
		}
		tr := a.activeTeamRuntime()
		if tr == nil || tr.Exchange == nil {
			return nil, os.ErrNotExist
		}
		rc, _, err := tr.Exchange.Open(ctx, objID)
		if err != nil {
			if errors.Is(err, exchange.ErrNotFound) {
				return nil, os.ErrNotExist
			}
			return nil, err
		}
		return rc, nil
	}
}

func (a *App) makeExchangePreviewResolver() team.ExchangePreviewResolver {
	return func(ctx context.Context, req team.ExchangePreviewResolveRequest) (team.ExchangePreviewResolveResult, error) {
		if a == nil {
			return team.ExchangePreviewResolveResult{}, fmt.Errorf("app is not configured")
		}
		tr := a.activeTeamRuntime()
		if tr == nil || tr.Exchange == nil || tr.Store == nil {
			return team.ExchangePreviewResolveResult{}, fmt.Errorf("exchange runtime unavailable")
		}
		objID := exchange.ParseObjectID(req.ExchangeURI)
		if objID == "" {
			return team.ExchangePreviewResolveResult{Missing: true}, nil
		}

		now := time.Now().UTC()
		meta, err := tr.Exchange.Head(ctx, objID)
		if err != nil {
			if errors.Is(err, exchange.ErrNotFound) {
				if rawObj, rawErr := tr.Store.GetExchangeObjectAny(ctx, objID); rawErr == nil {
					return team.ExchangePreviewResolveResult{
						Filename:    rawObj.Filename,
						DisplayName: rawObj.DisplayName,
						SizeBytes:   rawObj.SizeBytes,
						MimeType:    team.EffectiveExchangeMIME(rawObj.Filename, rawObj.MimeType, nil),
						Expired:     true,
					}, nil
				}
				return team.ExchangePreviewResolveResult{Missing: true}, nil
			}
			return team.ExchangePreviewResolveResult{}, err
		}
		if !meta.Pinned && !meta.ExpiresAt.IsZero() && meta.ExpiresAt.Before(now) {
			return team.ExchangePreviewResolveResult{
				Filename:    meta.Filename,
				DisplayName: meta.DisplayName,
				SizeBytes:   meta.SizeBytes,
				MimeType:    meta.MimeType,
				Expired:     true,
			}, nil
		}
		if reqProj := strings.TrimSpace(req.ProjectID); reqProj != "" &&
			strings.TrimSpace(meta.ProjectID) != "" &&
			strings.TrimSpace(meta.ProjectID) != reqProj {
			return team.ExchangePreviewResolveResult{Forbidden: true}, nil
		}

		if err := tr.Exchange.ExtendExpiryAtLeast(ctx, meta.ID, now.Add(exchangePreviewLinkMinTTL)); err != nil {
			// Best-effort extension; do not block preview link generation.
		}

		a.mu.Lock()
		previewer := a.finalBlockPreviewer
		shuttingDown := a.shuttingDown
		a.mu.Unlock()
		if previewer == nil || shuttingDown {
			return team.ExchangePreviewResolveResult{}, fmt.Errorf("previewer unavailable")
		}
		publisher, ok := previewer.(interface {
			PublishPreparedPreview(ctx context.Context, req previewpkg.FinalBlockPreviewRequest, artifact previewpkg.PreparedPreviewArtifact) (previewpkg.PreviewPublishResult, error)
		})
		if !ok {
			return team.ExchangePreviewResolveResult{}, fmt.Errorf("previewer does not support prepared external preview")
		}

		displayName := strings.TrimSpace(meta.DisplayName)
		if displayName == "" {
			displayName = strings.TrimSpace(meta.Filename)
		}
		artifactKind, rendererKind := classifyExchangePreviewArtifact(meta.Filename, meta.MimeType, meta.SizeBytes)
		metaNotice := buildExchangePreviewNotice(tr.Store, ctx, meta)

		prepared := previewpkg.PreparedPreviewArtifact{
			SourcePath:      fmt.Sprintf("exchange://%s/%s", meta.ID, meta.Filename),
			DisplayName:     displayName,
			ContentHash:     meta.SHA256,
			ArtifactKind:    artifactKind,
			MIMEType:        meta.MimeType,
			RendererKind:    rendererKind,
			SizeBytes:       meta.SizeBytes,
			ExternalBlobRef: "exchange:" + meta.ID,
			MetaNotice:      metaNotice,
		}
		if rendererKind != "download" && meta.SizeBytes > 0 && meta.SizeBytes <= exchangePreviewMaxRenderBytes {
			rc, _, openErr := tr.Exchange.Open(ctx, meta.ID)
			if openErr != nil {
				if errors.Is(openErr, exchange.ErrNotFound) {
					return team.ExchangePreviewResolveResult{
						Filename:    meta.Filename,
						DisplayName: meta.DisplayName,
						SizeBytes:   meta.SizeBytes,
						MimeType:    meta.MimeType,
						Expired:     true,
					}, nil
				}
				return team.ExchangePreviewResolveResult{}, openErr
			}
			content, readErr := io.ReadAll(io.LimitReader(rc, exchangePreviewMaxRenderBytes+1))
			_ = rc.Close()
			if readErr != nil {
				return team.ExchangePreviewResolveResult{}, readErr
			}
			if int64(len(content)) <= exchangePreviewMaxRenderBytes && len(content) > 0 {
				prepared.Bytes = content
				if artifactKind == "markdown" {
					prepared.Text = string(content)
				}
			} else {
				prepared.ArtifactKind = "binary"
				prepared.RendererKind = "download"
			}
		}

		pubRes, err := publisher.PublishPreparedPreview(ctx, req.PreviewReq, prepared)
		if err != nil {
			return team.ExchangePreviewResolveResult{}, err
		}
		kind := "web"
		switch {
		case pubRes.PublisherID == "drive_markdown_link":
			kind = "drive"
		case prepared.RendererKind == "download":
			kind = "download"
		}
		return team.ExchangePreviewResolveResult{
			URL:         pubRes.URL,
			Filename:    meta.Filename,
			DisplayName: meta.DisplayName,
			SizeBytes:   meta.SizeBytes,
			MimeType:    meta.MimeType,
			Kind:        kind,
		}, nil
	}
}

func classifyExchangePreviewArtifact(filename, mimeType string, sizeBytes int64) (artifactKind, rendererKind string) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	baseMIME := strings.ToLower(strings.TrimSpace(mimeType))
	if idx := strings.IndexByte(baseMIME, ';'); idx >= 0 {
		baseMIME = strings.TrimSpace(baseMIME[:idx])
	}
	switch {
	case ext == ".md" || ext == ".markdown" || baseMIME == "text/markdown":
		artifactKind, rendererKind = "markdown", "markdown"
	case ext == ".html" || ext == ".htm" || baseMIME == "text/html":
		artifactKind, rendererKind = "html", "html_source"
	case ext == ".svg" || baseMIME == "image/svg+xml":
		artifactKind, rendererKind = "svg", "svg_source"
	case ext == ".pdf" || baseMIME == "application/pdf":
		artifactKind, rendererKind = "pdf", "pdf"
	case ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp" || strings.HasPrefix(baseMIME, "image/"):
		artifactKind, rendererKind = "image", "image"
	case strings.HasPrefix(baseMIME, "text/") ||
		baseMIME == "application/json" ||
		baseMIME == "application/x-ndjson" ||
		baseMIME == "application/yaml" ||
		baseMIME == "application/xml" ||
		ext == ".toml" || ext == ".ini" || ext == ".cfg" || ext == ".conf" ||
		ext == ".py" || ext == ".go" || ext == ".js" || ext == ".ts" || ext == ".tsx" || ext == ".jsx" ||
		ext == ".sh" || ext == ".sql" || ext == ".csv" || ext == ".log" || ext == ".txt":
		artifactKind, rendererKind = "text", "text"
	default:
		artifactKind, rendererKind = "binary", "download"
	}
	if sizeBytes <= 0 || sizeBytes > exchangePreviewMaxRenderBytes {
		return "binary", "download"
	}
	return artifactKind, rendererKind
}

func buildExchangePreviewNotice(store *team.Store, ctx context.Context, meta *exchange.StoredObjectMeta) string {
	if meta == nil {
		return ""
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("大小 %s", team.HumanReadableBytes(meta.SizeBytes)))
	if meta.MimeType != "" {
		parts = append(parts, meta.MimeType)
	}
	if src := strings.TrimSpace(meta.SourcePath); src != "" && src != strings.TrimSpace(meta.Filename) {
		parts = append(parts, "原路径 "+src)
	}
	if roleID := strings.TrimSpace(meta.UploaderRoleID); roleID != "" && store != nil {
		if r, err := store.GetRole(ctx, roleID); err == nil && strings.TrimSpace(r.Name) != "" {
			parts = append(parts, "上传者 "+r.Name)
		}
	} else if nodeID := strings.TrimSpace(meta.UploaderNodeID); nodeID != "" {
		parts = append(parts, "节点 "+nodeID)
	}
	return "跨机交换产物（" + strings.Join(parts, " · ") + "）。"
}
