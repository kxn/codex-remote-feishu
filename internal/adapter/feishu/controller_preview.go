package feishu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
)

type gatewayPreviewRuntime interface {
	previewpkg.FinalBlockPreviewService
	previewpkg.FinalBlockPreviewMaintenanceService
	previewpkg.WebPreviewConfigurable
	previewpkg.RemotePreviewConfigurable
	previewpkg.WebPreviewCacheAdminService
	previewpkg.WebPreviewRouteService
	SetExternalBlobOpener(previewpkg.ExternalBlobOpener)
	PublishPreparedPreview(context.Context, previewpkg.FinalBlockPreviewRequest, previewpkg.PreparedPreviewArtifact) (previewpkg.PreviewPublishResult, error)
}

type noopGatewayPreviewer struct{}

func (noopGatewayPreviewer) RewriteFinalBlock(_ context.Context, req previewpkg.FinalBlockPreviewRequest) (previewpkg.FinalBlockPreviewResult, error) {
	return previewpkg.FinalBlockPreviewResult{Block: req.Block}, nil
}

func (noopGatewayPreviewer) RunBackgroundMaintenance(context.Context) {}

func (noopGatewayPreviewer) SetWebPreviewPublisher(previewpkg.WebPreviewPublisher) {}

func (noopGatewayPreviewer) SetExternalBlobOpener(previewpkg.ExternalBlobOpener) {}

func (noopGatewayPreviewer) SetRemotePreviewSnapshotter(previewpkg.RemotePreviewSnapshotter) {}

func (noopGatewayPreviewer) WebPreviewCacheStatus() (previewpkg.WebPreviewCacheStatus, error) {
	return previewpkg.WebPreviewCacheStatus{}, nil
}

func (noopGatewayPreviewer) CleanupWebPreviewCache(time.Time, int, bool) (previewpkg.WebPreviewCacheCleanupResult, error) {
	return previewpkg.WebPreviewCacheCleanupResult{}, nil
}

func (noopGatewayPreviewer) PublishPreparedPreview(context.Context, previewpkg.FinalBlockPreviewRequest, previewpkg.PreparedPreviewArtifact) (previewpkg.PreviewPublishResult, error) {
	return previewpkg.PreviewPublishResult{}, fmt.Errorf("gateway previewer not configured")
}

func (noopGatewayPreviewer) ServeWebPreview(http.ResponseWriter, *http.Request, string, string, bool) bool {
	return false
}

func (c *MultiGatewayController) RewriteFinalBlock(ctx context.Context, req previewpkg.FinalBlockPreviewRequest) (result previewpkg.FinalBlockPreviewResult, err error) {
	result = previewpkg.FinalBlockPreviewResult{Block: req.Block}
	resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		SelectionPolicy:  eventcontract.GatewaySelectionAllowSurfaceDerived,
		FailurePolicy:    eventcontract.GatewayFailureNoop,
	}, gatewayTargetRequirePreviewer)
	if !resolution.ok() {
		return result, nil
	}
	req.GatewayID = resolution.GatewayID
	return resolution.Worker.previewer.RewriteFinalBlock(ctx, req)
}

func (c *MultiGatewayController) PublishPreparedPreview(ctx context.Context, req previewpkg.FinalBlockPreviewRequest, artifact previewpkg.PreparedPreviewArtifact) (previewpkg.PreviewPublishResult, error) {
	resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		SelectionPolicy:  eventcontract.GatewaySelectionAllowSurfaceDerived,
		FailurePolicy:    eventcontract.GatewayFailureError,
	}, gatewayTargetRequirePreviewer)
	if !resolution.ok() {
		return previewpkg.PreviewPublishResult{}, resolution.errorf("publish prepared preview failed")
	}
	req.GatewayID = resolution.GatewayID
	return resolution.Worker.previewer.PublishPreparedPreview(ctx, req, artifact)
}

func (c *MultiGatewayController) SetExternalBlobOpener(opener previewpkg.ExternalBlobOpener) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.externalBlobOpener = opener
	for _, worker := range c.workers {
		if worker == nil || worker.previewer == nil {
			continue
		}
		worker.previewer.SetExternalBlobOpener(opener)
	}
}

func (c *MultiGatewayController) SetWebPreviewPublisher(publisher previewpkg.WebPreviewPublisher) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.webPreviewPublisher = publisher
	for _, worker := range c.workers {
		if worker == nil || worker.previewer == nil {
			continue
		}
		worker.previewer.SetWebPreviewPublisher(publisher)
	}
}

func (c *MultiGatewayController) ServeWebPreview(w http.ResponseWriter, r *http.Request, scopePublicID, previewID string, download bool) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, worker := range c.workers {
		if worker == nil || worker.previewer == nil {
			continue
		}
		if worker.previewer.ServeWebPreview(w, r, scopePublicID, previewID, download) {
			return true
		}
	}
	return false
}

func (c *MultiGatewayController) SetRemotePreviewSnapshotter(snapshotter previewpkg.RemotePreviewSnapshotter) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remotePreviewSnapshot = snapshotter
	for _, worker := range c.workers {
		if worker == nil || worker.previewer == nil {
			continue
		}
		worker.previewer.SetRemotePreviewSnapshotter(snapshotter)
	}
}

func (c *MultiGatewayController) snapshotActivePreviewers() []gatewayPreviewRuntime {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]gatewayPreviewRuntime, 0, len(c.workers))
	for _, worker := range c.workers {
		if worker == nil || worker.previewer == nil {
			continue
		}
		out = append(out, worker.previewer)
	}
	return out
}

func (c *MultiGatewayController) WebPreviewCacheStatus() (previewpkg.WebPreviewCacheStatus, error) {
	previewers := c.snapshotActivePreviewers()
	var (
		out      previewpkg.WebPreviewCacheStatus
		dirs     []string
		seenDirs = map[string]bool{}
		errs     []error
	)
	for _, p := range previewers {
		st, err := p.WebPreviewCacheStatus()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out.FileCount += st.FileCount
		out.RecordCount += st.RecordCount
		out.TotalBytes += st.TotalBytes
		if st.MaxBytes > out.MaxBytes {
			out.MaxBytes = st.MaxBytes
		}
		if out.TTLHours == 0 && st.TTLHours > 0 {
			out.TTLHours = st.TTLHours
		}
		if root := strings.TrimSpace(st.RootDir); root != "" && !seenDirs[root] {
			seenDirs[root] = true
			dirs = append(dirs, root)
		}
	}
	if len(dirs) == 1 {
		out.RootDir = dirs[0]
	} else if len(dirs) > 1 {
		out.RootDir = filepath.Dir(dirs[0])
	}
	return out, errors.Join(errs...)
}

func (c *MultiGatewayController) CleanupWebPreviewCache(now time.Time, olderThanHours int, purgeAll bool) (previewpkg.WebPreviewCacheCleanupResult, error) {
	previewers := c.snapshotActivePreviewers()
	var (
		out      previewpkg.WebPreviewCacheCleanupResult
		dirs     []string
		seenDirs = map[string]bool{}
		errs     []error
	)
	for _, p := range previewers {
		res, err := p.CleanupWebPreviewCache(now, olderThanHours, purgeAll)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out.DeletedFiles += res.DeletedFiles
		out.DeletedBytes += res.DeletedBytes
		out.RemainingFileCount += res.RemainingFileCount
		out.RemainingBytes += res.RemainingBytes
		if root := strings.TrimSpace(res.RootDir); root != "" && !seenDirs[root] {
			seenDirs[root] = true
			dirs = append(dirs, root)
		}
	}
	if len(dirs) == 1 {
		out.RootDir = dirs[0]
	} else if len(dirs) > 1 {
		out.RootDir = filepath.Dir(dirs[0])
	}
	return out, errors.Join(errs...)
}
