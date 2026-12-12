package nodehub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

const (
	// DefaultDataPlaneRPCTimeout bounds heavier remote git/exchange operations
	// when callers do not pass an explicit context deadline.
	DefaultDataPlaneRPCTimeout = 5 * time.Minute
)

var (
	// ErrSessionNotOwned indicates a session ID is bound to another node/connection.
	ErrSessionNotOwned = errors.New("nodehub: session not bound to node")
)

// SetSessionEventHandler registers the callback invoked when a remote node streams
// live single-chat session events. Callbacks execute without Registry locks held.
func (r *Registry) SetSessionEventHandler(fn func(nodeID, sessionID string, evt agentproto.Event)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onSessionEvent = fn
}

// SetSessionDisconnectHandler registers the callback invoked when a fenced remote
// single-chat session disconnects (either explicitly or via node WS drop).
func (r *Registry) SetSessionDisconnectHandler(fn func(nodeID, sessionID, reason string)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onSessionDisconnect = fn
}

// SetSessionHelloHandler registers the callback invoked when a remote session emits hello.
func (r *Registry) SetSessionHelloHandler(fn func(nodeID string, hello agentproto.Hello)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onSessionHello = fn
}

// SetSessionCommandAckHandler registers the callback invoked for async command acks.
func (r *Registry) SetSessionCommandAckHandler(fn func(nodeID string, ack agentproto.CommandAck)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onSessionCommandAck = fn
}

// HandleSessionEvent routes an inbound MethodSessionEvents envelope after verifying
// connection currency and session-to-connection fencing.
func (r *Registry) HandleSessionEvent(nc *nodeConn, env Envelope) {
	if r == nil || nc == nil || len(env.Payload) == 0 {
		return
	}
	sessionID, events := decodeInboundSessionEvents(env.Payload)
	if sessionID == "" || len(events) == 0 {
		return
	}

	r.mu.RLock()
	fenced := r.isSessionFencedLocked(nc, sessionID)
	handler := r.onSessionEvent
	r.mu.RUnlock()
	if !fenced || handler == nil {
		return
	}
	for _, ev := range events {
		handler(nc.nodeID, sessionID, ev)
	}
}

// HandleSessionDisconnect routes an inbound MethodSessionDisconnect envelope after
// verifying session-to-connection fencing and clears active session state.
func (r *Registry) HandleSessionDisconnect(nc *nodeConn, env Envelope) {
	if r == nil || nc == nil || len(env.Payload) == 0 {
		return
	}
	var ev SessionDisconnectEvent
	if err := json.Unmarshal(env.Payload, &ev); err != nil {
		return
	}
	sessionID := strings.TrimSpace(ev.InstanceID)
	if sessionID == "" {
		return
	}

	r.mu.Lock()
	if !r.isSessionFencedLocked(nc, sessionID) {
		r.mu.Unlock()
		return
	}
	delete(r.sessions, sessionID)
	handler := r.onSessionDisconnect
	r.mu.Unlock()

	if handler != nil {
		reason := strings.TrimSpace(ev.Reason)
		if reason == "" {
			reason = "disconnected"
		}
		handler(nc.nodeID, sessionID, reason)
	}
}

func (r *Registry) handleSessionHello(nc *nodeConn, env Envelope) {
	if r == nil || nc == nil || len(env.Payload) == 0 {
		return
	}
	var hello agentproto.Hello
	if err := json.Unmarshal(env.Payload, &hello); err != nil {
		return
	}
	sessionID := strings.TrimSpace(hello.Instance.InstanceID)
	if sessionID == "" {
		return
	}

	r.mu.RLock()
	fenced := r.isSessionFencedLocked(nc, sessionID)
	handler := r.onSessionHello
	r.mu.RUnlock()
	if !fenced || handler == nil {
		return
	}
	handler(nc.nodeID, hello)
}

func (r *Registry) handleSessionCommandAck(nc *nodeConn, env Envelope) {
	if r == nil || nc == nil || len(env.Payload) == 0 {
		return
	}
	var ack agentproto.CommandAck
	if err := json.Unmarshal(env.Payload, &ack); err != nil {
		return
	}
	sessionID := strings.TrimSpace(ack.InstanceID)
	r.mu.RLock()
	current := r.conns[nc.nodeID] == nc
	fenced := current && (sessionID == "" || r.isSessionFencedLocked(nc, sessionID))
	handler := r.onSessionCommandAck
	r.mu.RUnlock()
	if !fenced || handler == nil {
		return
	}
	handler(nc.nodeID, ack)
}

func (r *Registry) isSessionFencedLocked(nc *nodeConn, sessionID string) bool {
	if nc == nil || sessionID == "" || r.conns[nc.nodeID] != nc {
		return false
	}
	binding, ok := r.sessions[sessionID]
	return ok && binding.nodeID == nc.nodeID && binding.connID == nc.id
}

func (r *Registry) watchConnDisconnectSessions(nc *nodeConn) {
	if r == nil || nc == nil {
		return
	}
	<-nc.disconnected

	r.mu.Lock()
	var dropped []string
	for sessionID, binding := range r.sessions {
		if binding.nodeID == nc.nodeID && binding.connID == nc.id {
			delete(r.sessions, sessionID)
			dropped = append(dropped, sessionID)
		}
	}
	handler := r.onSessionDisconnect
	r.mu.Unlock()

	if handler == nil || len(dropped) == 0 {
		return
	}
	sort.Strings(dropped)
	for _, sessionID := range dropped {
		handler(nc.nodeID, sessionID, "node_disconnected")
	}
}

func decodeInboundSessionEvents(raw json.RawMessage) (string, []agentproto.Event) {
	var batch agentproto.EventBatch
	if err := json.Unmarshal(raw, &batch); err == nil && strings.TrimSpace(batch.InstanceID) != "" && len(batch.Events) > 0 {
		return strings.TrimSpace(batch.InstanceID), batch.Events
	}
	var single struct {
		InstanceID string            `json:"instance_id"`
		LegacyID   string            `json:"instanceId"`
		SessionID  string            `json:"session_id"`
		Event      *agentproto.Event `json:"event"`
	}
	if err := json.Unmarshal(raw, &single); err == nil && single.Event != nil {
		id := strings.TrimSpace(single.InstanceID)
		if id == "" {
			id = strings.TrimSpace(single.LegacyID)
		}
		if id == "" {
			id = strings.TrimSpace(single.SessionID)
		}
		if id != "" {
			return id, []agentproto.Event{*single.Event}
		}
	}
	return "", nil
}

// StartSession opens a fenced headless interactive session on nodeID.
func (r *Registry) StartSession(ctx context.Context, nodeID string, req SessionStartRequest) (SessionStartResponse, error) {
	if r == nil {
		return SessionStartResponse{}, ErrNodeOffline
	}
	nodeID = team.NormalizeNodeID(nodeID)
	sessionID := strings.TrimSpace(req.InstanceID)
	if sessionID == "" {
		return SessionStartResponse{}, fmt.Errorf("instance_id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	r.mu.RLock()
	nc := r.conns[nodeID]
	r.mu.RUnlock()
	if nc == nil {
		return SessionStartResponse{}, fmt.Errorf("%w: %s", ErrNodeOffline, nodeID)
	}
	if err := r.checkCompatibilityContext(ctx, nodeID); err != nil {
		return SessionStartResponse{}, err
	}

	r.mu.Lock()
	nc = r.conns[nodeID]
	if nc == nil {
		r.mu.Unlock()
		return SessionStartResponse{}, fmt.Errorf("%w: %s", ErrNodeOffline, nodeID)
	}
	if r.sessions == nil {
		r.sessions = map[string]sessionBinding{}
	}
	binding := sessionBinding{nodeID: nodeID, connID: nc.id}
	r.sessions[sessionID] = binding
	needWatch := false
	nc.sessionWatchOnce.Do(func() { needWatch = true })
	r.mu.Unlock()

	if needWatch {
		go r.watchConnDisconnectSessions(nc)
	}

	var out SessionStartResponse
	if err := r.callConn(ctx, nc, MethodSessionStartHeadless, req, &out); err != nil {
		r.releaseSessionBinding(sessionID, binding)
		return SessionStartResponse{}, err
	}
	if !out.Accepted {
		r.releaseSessionBinding(sessionID, binding)
		return out, fmt.Errorf("node %s rejected session %s", nodeID, sessionID)
	}
	return out, nil
}

func (r *Registry) releaseSessionBinding(sessionID string, expected sessionBinding) {
	r.mu.Lock()
	if cur, ok := r.sessions[sessionID]; ok && cur == expected {
		delete(r.sessions, sessionID)
	}
	r.mu.Unlock()
}

// KillSession terminates an active headless session on nodeID.
func (r *Registry) KillSession(ctx context.Context, nodeID string, req SessionKillRequest) error {
	if r == nil {
		return ErrNodeOffline
	}
	nodeID = team.NormalizeNodeID(nodeID)
	sessionID := strings.TrimSpace(req.InstanceID)
	if sessionID == "" {
		return fmt.Errorf("instance_id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := r.checkCompatibilityContext(ctx, nodeID); err != nil {
		return err
	}
	var ack map[string]any
	return r.Call(ctx, nodeID, MethodSessionKillHeadless, req, &ack)
}

// SendSessionCommand forwards an interactive command to a fenced session on nodeID.
func (r *Registry) SendSessionCommand(ctx context.Context, nodeID string, req SessionCommandEnvelope) error {
	if r == nil {
		return ErrNodeOffline
	}
	nodeID = team.NormalizeNodeID(nodeID)
	sessionID := strings.TrimSpace(req.InstanceID)
	if sessionID == "" {
		return fmt.Errorf("instance_id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := r.checkCompatibilityContext(ctx, nodeID); err != nil {
		return err
	}
	r.mu.RLock()
	if binding, ok := r.sessions[sessionID]; ok && binding.nodeID != nodeID {
		r.mu.RUnlock()
		return fmt.Errorf("%w: %s belongs to %s, not %s", ErrSessionNotOwned, sessionID, binding.nodeID, nodeID)
	}
	r.mu.RUnlock()

	var ack map[string]any
	return r.Call(ctx, nodeID, MethodSessionCommand, req, &ack)
}

// CatalogWorkspaces queries recent backend workspaces persisted on nodeID.
func (r *Registry) CatalogWorkspaces(ctx context.Context, nodeID string, req CatalogWorkspacesRequest) (CatalogWorkspacesResponse, error) {
	var out CatalogWorkspacesResponse
	if err := r.callCompatible(ctx, nodeID, MethodCatalogWorkspaces, req, &out); err != nil {
		return CatalogWorkspacesResponse{}, err
	}
	return out, nil
}

// CatalogThreads queries recent persisted backend threads on nodeID.
func (r *Registry) CatalogThreads(ctx context.Context, nodeID string, req CatalogThreadsRequest) (CatalogThreadsResponse, error) {
	var out CatalogThreadsResponse
	if err := r.callCompatible(ctx, nodeID, MethodCatalogThreads, req, &out); err != nil {
		return CatalogThreadsResponse{}, err
	}
	return out, nil
}

// FSList browses directories and platform roots on nodeID.
func (r *Registry) FSList(ctx context.Context, nodeID string, req FSListRequest) (FSListResponse, error) {
	var out FSListResponse
	if err := r.callCompatible(ctx, nodeID, MethodFSList, req, &out); err != nil {
		return FSListResponse{}, err
	}
	return out, nil
}

// GitImport clones a git repository onto nodeID's workspace root.
func (r *Registry) GitImport(ctx context.Context, nodeID string, req GitImportRequest) (GitImportResponse, error) {
	ctx, cancel := dataPlaneContext(ctx)
	defer cancel()
	var out GitImportResponse
	if err := r.callCompatible(ctx, nodeID, MethodGitImport, req, &out); err != nil {
		return GitImportResponse{}, err
	}
	return out, nil
}

// GitWorktreeCreate creates a new git worktree for an existing repo on nodeID.
func (r *Registry) GitWorktreeCreate(ctx context.Context, nodeID string, req GitWorktreeCreateRequest) (GitWorktreeCreateResponse, error) {
	ctx, cancel := dataPlaneContext(ctx)
	defer cancel()
	var out GitWorktreeCreateResponse
	if err := r.callCompatible(ctx, nodeID, MethodGitWorktreeCreate, req, &out); err != nil {
		return GitWorktreeCreateResponse{}, err
	}
	return out, nil
}

// FileStage asks nodeID to download an Exchange object into its staging directory.
func (r *Registry) FileStage(ctx context.Context, nodeID string, req FileStageRequest) (FileStageResponse, error) {
	ctx, cancel := dataPlaneContext(ctx)
	defer cancel()
	var out FileStageResponse
	if err := r.callCompatible(ctx, nodeID, MethodFileStage, req, &out); err != nil {
		return FileStageResponse{}, err
	}
	return out, nil
}

// FileExport asks nodeID to upload a local file on nodeID to Hub Exchange.
func (r *Registry) FileExport(ctx context.Context, nodeID string, req FileExportRequest) (FileExportResponse, error) {
	ctx, cancel := dataPlaneContext(ctx)
	defer cancel()
	var out FileExportResponse
	if err := r.callCompatible(ctx, nodeID, MethodFileExport, req, &out); err != nil {
		return FileExportResponse{}, err
	}
	return out, nil
}

// PreviewSnapshot asks nodeID to snapshot a referenced workspace file into its local blob cache.
func (r *Registry) PreviewSnapshot(ctx context.Context, nodeID string, req PreviewSnapshotRequest) (PreviewSnapshotResponse, error) {
	ctx, cancel := dataPlaneContext(ctx)
	defer cancel()
	var out PreviewSnapshotResponse
	if err := r.callCompatible(ctx, nodeID, MethodPreviewSnapshot, req, &out); err != nil {
		return PreviewSnapshotResponse{}, err
	}
	return out, nil
}

// PreviewRead streams a chunk of a previously snapshotted preview blob from nodeID.
func (r *Registry) PreviewRead(ctx context.Context, nodeID string, req PreviewReadRequest) (PreviewReadResponse, error) {
	ctx, cancel := dataPlaneContext(ctx)
	defer cancel()
	var out PreviewReadResponse
	if err := r.callCompatible(ctx, nodeID, MethodPreviewRead, req, &out); err != nil {
		return PreviewReadResponse{}, err
	}
	return out, nil
}

// PreviewCacheStatus queries the preview blob cache usage on nodeID.
func (r *Registry) PreviewCacheStatus(ctx context.Context, nodeID string) (PreviewCacheStatusResponse, error) {
	ctx, cancel := dataPlaneContext(ctx)
	defer cancel()
	var out PreviewCacheStatusResponse
	if err := r.callCompatible(ctx, nodeID, MethodPreviewCacheStatus, struct{}{}, &out); err != nil {
		return PreviewCacheStatusResponse{}, err
	}
	return out, nil
}

// PreviewCacheCleanup triggers preview blob cache eviction/cleanup on nodeID.
func (r *Registry) PreviewCacheCleanup(ctx context.Context, nodeID string, req PreviewCacheCleanupRequest) (PreviewCacheCleanupResponse, error) {
	ctx, cancel := dataPlaneContext(ctx)
	defer cancel()
	var out PreviewCacheCleanupResponse
	if err := r.callCompatible(ctx, nodeID, MethodPreviewCacheCleanup, req, &out); err != nil {
		return PreviewCacheCleanupResponse{}, err
	}
	return out, nil
}

func (r *Registry) callCompatible(ctx context.Context, nodeID, method string, req, resp any) error {
	if r == nil {
		return ErrNodeOffline
	}
	if ctx == nil {
		ctx = context.Background()
	}
	nodeID = team.NormalizeNodeID(nodeID)
	if err := r.checkCompatibilityContext(ctx, nodeID); err != nil {
		return err
	}
	return r.Call(ctx, nodeID, method, req, resp)
}

func dataPlaneContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, DefaultDataPlaneRPCTimeout)
}
