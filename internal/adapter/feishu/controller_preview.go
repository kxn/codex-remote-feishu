package feishu

import (
	"context"
	"fmt"
	"net/http"

	previewpkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/preview"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
)

type gatewayPreviewRuntime interface {
	previewpkg.FinalBlockPreviewService
	previewpkg.FinalBlockPreviewMaintenanceService
	previewpkg.WebPreviewConfigurable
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
