package feishu

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	gatewaypkg "github.com/kxn/codex-remote-feishu/internal/adapter/feishu/gateway"
	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
)

func (c *MultiGatewayController) Start(ctx context.Context, handler ActionHandler) error {
	c.lifecycleMu.Lock()
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		c.lifecycleMu.Unlock()
		return nil
	}
	c.started = true
	c.startCtx = ctx
	c.actionHandler = handler
	workerIDs := c.workerIDsLocked()
	c.mu.Unlock()

	for _, gatewayID := range workerIDs {
		c.mu.Lock()
		_ = c.ensureWorkerRunningLocked(gatewayID)
		c.mu.Unlock()
	}
	c.lifecycleMu.Unlock()

	<-ctx.Done()
	c.lifecycleMu.Lock()
	c.stopAllWorkers()
	c.mu.Lock()
	c.started = false
	c.startCtx = nil
	c.actionHandler = nil
	c.mu.Unlock()
	c.lifecycleMu.Unlock()
	return nil
}

func (c *MultiGatewayController) Apply(ctx context.Context, operations []Operation) error {
	grouped := map[string][]int{}
	groupWorkers := map[string]*gatewayWorker{}

	for i, operation := range operations {
		resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
			GatewayID:        operation.GatewayID,
			SurfaceSessionID: operation.SurfaceSessionID,
			SelectionPolicy:  eventcontract.GatewaySelectionAllowSoleGatewayFallback,
			FailurePolicy:    eventcontract.GatewayFailureError,
		}, gatewayTargetRequireRuntime)
		if !resolution.ok() {
			return resolution.errorf("gateway apply failed")
		}
		grouped[resolution.GatewayID] = append(grouped[resolution.GatewayID], i)
		groupWorkers[resolution.GatewayID] = resolution.Worker
	}

	for gatewayID, indexes := range grouped {
		worker := groupWorkers[gatewayID]
		group := make([]Operation, 0, len(indexes))
		for _, index := range indexes {
			group = append(group, operations[index])
		}
		if err := worker.runtime.Apply(ctx, group); err != nil {
			c.updateWorkerError(gatewayID, err)
			return err
		}
		for i, index := range indexes {
			operations[index] = group[i]
		}
	}
	return nil
}

func (c *MultiGatewayController) SendIMFile(ctx context.Context, req IMFileSendRequest) (IMFileSendResult, error) {
	result := IMFileSendResult{
		GatewayID:        gatewaypkg.NormalizeGatewayID(req.GatewayID),
		SurfaceSessionID: strings.TrimSpace(req.SurfaceSessionID),
	}

	resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		SelectionPolicy:  eventcontract.GatewaySelectionAllowSoleGatewayFallback,
		FailurePolicy:    eventcontract.GatewayFailureTypedError,
	}, gatewayTargetRequireRuntime)
	if !resolution.ok() {
		return result, resolution.fileSendError()
	}
	req.GatewayID = resolution.GatewayID
	result.GatewayID = resolution.GatewayID

	result, err := resolution.Worker.runtime.SendIMFile(ctx, req)
	if err != nil {
		c.updateWorkerError(resolution.GatewayID, err)
		return result, err
	}
	if result.GatewayID == "" {
		result.GatewayID = resolution.GatewayID
	}
	return result, nil
}

func (c *MultiGatewayController) SendIMImage(ctx context.Context, req IMImageSendRequest) (IMImageSendResult, error) {
	result := IMImageSendResult{
		GatewayID:        gatewaypkg.NormalizeGatewayID(req.GatewayID),
		SurfaceSessionID: strings.TrimSpace(req.SurfaceSessionID),
	}

	resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		SelectionPolicy:  eventcontract.GatewaySelectionAllowSoleGatewayFallback,
		FailurePolicy:    eventcontract.GatewayFailureTypedError,
	}, gatewayTargetRequireRuntime)
	if !resolution.ok() {
		return result, resolution.imageSendError()
	}
	req.GatewayID = resolution.GatewayID
	result.GatewayID = resolution.GatewayID

	result, err := resolution.Worker.runtime.SendIMImage(ctx, req)
	if err != nil {
		c.updateWorkerError(resolution.GatewayID, err)
		return result, err
	}
	if result.GatewayID == "" {
		result.GatewayID = resolution.GatewayID
	}
	return result, nil
}

func (c *MultiGatewayController) SendIMVideo(ctx context.Context, req IMVideoSendRequest) (IMVideoSendResult, error) {
	result := IMVideoSendResult{
		GatewayID:        gatewaypkg.NormalizeGatewayID(req.GatewayID),
		SurfaceSessionID: strings.TrimSpace(req.SurfaceSessionID),
	}

	resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		SelectionPolicy:  eventcontract.GatewaySelectionAllowSoleGatewayFallback,
		FailurePolicy:    eventcontract.GatewayFailureTypedError,
	}, gatewayTargetRequireRuntime)
	if !resolution.ok() {
		return result, resolution.videoSendError()
	}
	req.GatewayID = resolution.GatewayID
	result.GatewayID = resolution.GatewayID

	result, err := resolution.Worker.runtime.SendIMVideo(ctx, req)
	if err != nil {
		c.updateWorkerError(resolution.GatewayID, err)
		return result, err
	}
	if result.GatewayID == "" {
		result.GatewayID = resolution.GatewayID
	}
	return result, nil
}

func (c *MultiGatewayController) ReadChatInfo(ctx context.Context, req ChatInfoRequest) (ChatInfo, error) {
	resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
		GatewayID:        req.GatewayID,
		SurfaceSessionID: req.SurfaceSessionID,
		SelectionPolicy:  eventcontract.GatewaySelectionAllowSurfaceDerived,
		FailurePolicy:    eventcontract.GatewayFailureError,
	}, gatewayTargetRequireRuntime)
	if !resolution.ok() {
		return ChatInfo{}, resolution.errorf("read chat info failed")
	}
	req.GatewayID = resolution.GatewayID
	info, err := resolution.Worker.runtime.ReadChatInfo(ctx, req)
	if err != nil {
		c.updateWorkerError(resolution.GatewayID, err)
		return ChatInfo{}, err
	}
	return info, nil
}

func (c *MultiGatewayController) ReadDriveFileComments(ctx context.Context, req DriveFileCommentReadRequest) (DriveFileCommentReadResult, error) {
	result := DriveFileCommentReadResult{
		GatewayID: strings.TrimSpace(req.GatewayID),
		FileToken: strings.TrimSpace(req.FileToken),
		FileType:  strings.TrimSpace(req.FileType),
	}

	resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
		GatewayID:       req.GatewayID,
		SelectionPolicy: eventcontract.GatewaySelectionAllowSoleGatewayFallback,
		FailurePolicy:   eventcontract.GatewayFailureTypedError,
	}, gatewayTargetRequireRuntime)
	if !resolution.ok() {
		return result, resolution.driveFileCommentReadError()
	}
	req.GatewayID = resolution.GatewayID
	result.GatewayID = resolution.GatewayID

	result, err := resolution.Worker.runtime.ReadDriveFileComments(ctx, req)
	if err != nil {
		c.updateWorkerError(resolution.GatewayID, err)
		return result, err
	}
	if result.GatewayID == "" {
		result.GatewayID = resolution.GatewayID
	}
	return result, nil
}

func (c *MultiGatewayController) ClearGrantedPermissionBlocks(gatewayID string, scopes []AppScopeStatus) {
	gatewayID = gatewaypkg.NormalizeGatewayID(gatewayID)
	if gatewayID == "" {
		return
	}
	c.mu.RLock()
	worker := c.workers[gatewayID]
	c.mu.RUnlock()
	if worker == nil || worker.runtime == nil {
		return
	}
	clearer, ok := worker.runtime.(interface {
		ClearGrantedPermissionBlocks([]AppScopeStatus)
	})
	if !ok {
		return
	}
	clearer.ClearGrantedPermissionBlocks(scopes)
}

func (c *MultiGatewayController) ProjectDocumentAPI(gatewayID string) (*ProjectDocumentAPI, error) {
	resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
		GatewayID:       gatewayID,
		SelectionPolicy: eventcontract.GatewaySelectionAllowSoleGatewayFallback,
		FailurePolicy:   eventcontract.GatewayFailureError,
	}, gatewayTargetRequireRuntime)
	if !resolution.ok() {
		return nil, resolution.errorf("project document api failed")
	}
	provider, ok := resolution.Worker.runtime.(interface {
		ProjectDocumentAPI() *ProjectDocumentAPI
	})
	if !ok {
		return nil, fmt.Errorf("gateway %s runtime does not expose ProjectDocumentAPI", resolution.GatewayID)
	}
	api := provider.ProjectDocumentAPI()
	if api == nil {
		return nil, fmt.Errorf("gateway %s ProjectDocumentAPI unavailable", resolution.GatewayID)
	}
	return api, nil
}

func (c *MultiGatewayController) ProjectChatAPI(gatewayID string) (*ProjectChatAPI, error) {
	resolution := c.resolveGatewayTarget(eventcontract.TargetRef{
		GatewayID:       gatewayID,
		SelectionPolicy: eventcontract.GatewaySelectionAllowSoleGatewayFallback,
		FailurePolicy:   eventcontract.GatewayFailureError,
	}, gatewayTargetRequireRuntime)
	if !resolution.ok() {
		return nil, resolution.errorf("project chat api failed")
	}
	provider, ok := resolution.Worker.runtime.(interface {
		ProjectChatAPI() *ProjectChatAPI
	})
	if !ok {
		return nil, fmt.Errorf("gateway %s runtime does not expose ProjectChatAPI", resolution.GatewayID)
	}
	api := provider.ProjectChatAPI()
	if api == nil {
		return nil, fmt.Errorf("gateway %s ProjectChatAPI unavailable", resolution.GatewayID)
	}
	return api, nil
}

func (c *MultiGatewayController) ensureWorkerRunningLocked(gatewayID string) error {
	worker := c.workers[gatewayID]
	if worker == nil || !worker.config.Enabled || !workerHasCredentials(worker.config) {
		return nil
	}
	worker.generation++
	generation := worker.generation
	runtime := c.newGateway(worker.config)
	if runtime == nil {
		return fmt.Errorf("gateway %s runtime factory returned nil", gatewayID)
	}
	runtime.SetStateHook(func(state GatewayState, err error) {
		c.applyStateHook(gatewayID, generation, state, err)
	})
	worker.runtime = runtime
	worker.previewer = c.newPreviewer(runtime, worker.config)
	worker.previewer.SetWebPreviewPublisher(c.webPreviewPublisher)
	worker.previewer.SetExternalBlobOpener(c.externalBlobOpener)
	worker.previewer.SetRemotePreviewSnapshotter(c.remotePreviewSnapshot)
	worker.status.Disabled = false
	worker.status.State = GatewayStateConnecting
	worker.status.LastError = ""

	workerCtx, cancel := context.WithCancel(c.startCtx)
	worker.cancel = cancel
	worker.actionGate = newGatewayActionGate()
	handler := worker.actionGate.handler(c.actionHandler)
	go func(runtime gatewayRuntime, ctx context.Context) {
		err := runtime.Start(ctx, handler)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.applyStateHook(gatewayID, generation, GatewayStateDegraded, err)
			return
		}
		c.applyStateHook(gatewayID, generation, GatewayStateStopped, nil)
	}(runtime, workerCtx)
	go worker.previewer.RunBackgroundMaintenance(workerCtx)
	return nil
}

func (c *MultiGatewayController) applyStateHook(gatewayID string, generation uint64, state GatewayState, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	worker := c.workers[gatewayID]
	if worker == nil || worker.generation != generation {
		return
	}
	worker.status.State = state
	worker.status.Disabled = state == GatewayStateDisabled
	if state == GatewayStateConnected {
		worker.status.LastConnectedAt = time.Now().UTC()
		worker.status.LastError = ""
		return
	}
	if err != nil {
		worker.status.LastError = err.Error()
	}
}

func (c *MultiGatewayController) updateWorkerError(gatewayID string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	worker := c.workers[gatewayID]
	if worker == nil {
		return
	}
	worker.status.LastError = err.Error()
	if worker.status.State == GatewayStateConnected {
		worker.status.State = GatewayStateDegraded
	}
}

func (c *MultiGatewayController) stopAllWorkers() {
	c.mu.Lock()
	gates := make([]*gatewayActionGate, 0, len(c.workers))
	for _, worker := range c.workers {
		gates = append(gates, c.retireWorkerLocked(worker))
	}
	c.mu.Unlock()
	for _, gate := range gates {
		gate.wait()
	}
	c.mu.Lock()
	for _, worker := range c.workers {
		c.finishWorkerStopLocked(worker)
	}
	c.mu.Unlock()
}

func (c *MultiGatewayController) retireWorkerLocked(worker *gatewayWorker) *gatewayActionGate {
	if worker == nil {
		return nil
	}
	gate := worker.actionGate
	gate.close()
	if worker.cancel != nil {
		worker.cancel()
		worker.cancel = nil
	}
	if worker.runtime != nil || gate != nil {
		worker.generation++
	}
	if worker.config.Enabled {
		worker.status.State = GatewayStateStopped
	}
	return gate
}

func (c *MultiGatewayController) finishWorkerStopLocked(worker *gatewayWorker) {
	if worker == nil {
		return
	}
	worker.runtime = nil
	worker.previewer = nil
	worker.actionGate = nil
}

func (c *MultiGatewayController) workerIDsLocked() []string {
	ids := make([]string, 0, len(c.workers))
	for gatewayID := range c.workers {
		ids = append(ids, gatewayID)
	}
	sort.Strings(ids)
	return ids
}
