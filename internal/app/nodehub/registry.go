package nodehub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

const (
	DefaultHeartbeatTimeout = 45 * time.Second
	DefaultReapInterval     = 10 * time.Second
	DefaultRPCTimeout       = 30 * time.Second
	defaultWSWriteTimeout   = 10 * time.Second
	defaultWSPingInterval   = 20 * time.Second
)

var (
	ErrNodeOffline = errors.New("nodehub: node is offline")
)

type nodeConn struct {
	id               uint64
	nodeID           string
	conn             *websocket.Conn
	writeMu          sync.Mutex
	connectedAt      time.Time
	lastSeen         time.Time
	dispatchedRuns   map[string]struct{}
	offlineNotified  bool
	closed           bool
	closeOnce        sync.Once
	sessionWatchOnce sync.Once
	disconnected     chan struct{}
}

func (c *nodeConn) writeJSON(v any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(defaultWSWriteTimeout))
	return c.conn.WriteJSON(v)
}

func (c *nodeConn) writeControlPing(deadline time.Time) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.WriteControl(websocket.PingMessage, nil, deadline)
}

func (c *nodeConn) closeConn() {
	c.closeOnce.Do(func() {
		c.closed = true
		_ = c.conn.Close()
		close(c.disconnected)
	})
}

// NodeRestartEvent captures an Edge Node process restart (and optional binary
// upgrade) detected across registrations for the same node ID.
type NodeRestartEvent struct {
	NodeID          string    `json:"node_id"`
	DisplayName     string    `json:"display_name,omitempty"`
	PreviousVersion string    `json:"previous_version,omitempty"`
	CurrentVersion  string    `json:"current_version,omitempty"`
	VersionChanged  bool      `json:"version_changed"`
	PreviousBootID  string    `json:"previous_boot_id,omitempty"`
	CurrentBootID   string    `json:"current_boot_id,omitempty"`
	OccurredAt      time.Time `json:"occurred_at"`
}

type nodeIdentityMeta struct {
	os, arch         string
	displayName      string
	agentVersion     string
	bootID           string
	buildFingerprint string
	protocolVersion  int
}

func (m nodeIdentityMeta) nodeRecord(id string) team.NodeRecord {
	return team.NodeRecord{ID: id, OS: m.os, Arch: m.arch, ProtocolVersion: m.protocolVersion, AgentVersion: m.agentVersion, BuildFingerprint: m.buildFingerprint}
}

type connRegistrationState struct {
	done       chan struct{}
	registered bool
}

type sessionBinding struct {
	nodeID string
	connID uint64
}

type Registry struct {
	store               *team.Store
	heartbeatTimeout    time.Duration
	now                 func() time.Time
	onRunStream         func(nodeID string, ev team.RunStreamEvent)
	onNodeOnline        func(nodeID string)
	onNodeOffline       func(nodeID string, runIDs []string)
	onNodeRestart       func(NodeRestartEvent)
	onSessionHello      func(nodeID string, hello agentproto.Hello)
	onSessionEvent      func(nodeID string, sessionID string, ev agentproto.Event)
	onSessionCommandAck func(nodeID string, ack agentproto.CommandAck)
	onSessionDisconnect func(nodeID string, sessionID string, reason string)
	hubVersion          string
	hubBuildFingerprint string

	mu          sync.RWMutex
	nextID      atomic.Uint64
	conns       map[string]*nodeConn
	pending     map[string]chan Envelope
	nodeMeta    map[string]nodeIdentityMeta
	connReg     map[uint64]*connRegistrationState
	sessions    map[string]sessionBinding
	nodeDBMu    sync.Mutex
	nodeDBLocks map[string]*sync.Mutex
}

func NewRegistry(store *team.Store) *Registry {
	return &Registry{
		store:            store,
		heartbeatTimeout: DefaultHeartbeatTimeout,
		now:              func() time.Time { return time.Now().UTC() },
		conns:            map[string]*nodeConn{},
		pending:          map[string]chan Envelope{},
		nodeMeta:         map[string]nodeIdentityMeta{},
		connReg:          map[uint64]*connRegistrationState{},
		sessions:         map[string]sessionBinding{},
		nodeDBLocks:      map[string]*sync.Mutex{},
	}
}

func (r *Registry) lockNodeDB(nodeID string) func() {
	r.nodeDBMu.Lock()
	if r.nodeDBLocks == nil {
		r.nodeDBLocks = map[string]*sync.Mutex{}
	}
	mu := r.nodeDBLocks[nodeID]
	if mu == nil {
		mu = &sync.Mutex{}
		r.nodeDBLocks[nodeID] = mu
	}
	r.nodeDBMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func (r *Registry) SetRunStreamHandler(fn func(nodeID string, ev team.RunStreamEvent)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onRunStream = fn
}

func (r *Registry) SetNodeLifecycleHooks(onOnline func(nodeID string), onOffline func(nodeID string, runIDs []string)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onNodeOnline = onOnline
	r.onNodeOffline = onOffline
}

// SetRestartHandler registers a callback invoked outside Registry locks whenever
// a node registers with a different non-empty boot_id than its previous session.
func (r *Registry) SetRestartHandler(fn func(NodeRestartEvent)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onNodeRestart = fn
}

func (r *Registry) IsOnline(nodeID string) bool {
	if r == nil {
		return false
	}
	normalized := team.NormalizeNodeID(nodeID)
	if normalized == team.LocalNodeID {
		return true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.conns[normalized]
	return ok
}

func (r *Registry) Call(ctx context.Context, nodeID, method string, req any, resp any) error {
	if r == nil {
		return ErrNodeOffline
	}
	nodeID = team.NormalizeNodeID(nodeID)
	r.mu.RLock()
	nc := r.conns[nodeID]
	r.mu.RUnlock()
	if nc == nil {
		return fmt.Errorf("%w: %s", ErrNodeOffline, nodeID)
	}
	if methodRequiresCompatibility(method) {
		if err := r.checkCompatibilityContext(ctx, nodeID); err != nil {
			return err
		}
		r.mu.RLock()
		nc = r.conns[nodeID]
		r.mu.RUnlock()
		if nc == nil {
			return fmt.Errorf("%w: %s", ErrNodeOffline, nodeID)
		}
	}
	return r.callConn(ctx, nc, method, req, resp)
}

func (r *Registry) callConn(ctx context.Context, nc *nodeConn, method string, req any, resp any) error {
	if r == nil || nc == nil {
		return ErrNodeOffline
	}
	nodeID := nc.nodeID
	reqID := uuid.NewString()
	env, err := NewEnvelope(EnvelopeReq, reqID, method, nodeID, req, nil)
	if err != nil {
		return err
	}
	respCh := make(chan Envelope, 1)
	var dispatchedRunID string
	r.mu.Lock()
	if r.conns[nodeID] != nc {
		r.mu.Unlock()
		return fmt.Errorf("%w: %s connection replaced before %s", ErrNodeOffline, nodeID, method)
	}
	r.pending[reqID] = respCh
	if method == MethodRunStart {
		var dispatched struct {
			RunID string `json:"run_id"`
		}
		if json.Unmarshal(env.Payload, &dispatched) == nil && strings.TrimSpace(dispatched.RunID) != "" {
			dispatchedRunID = strings.TrimSpace(dispatched.RunID)
			if nc.dispatchedRuns == nil {
				nc.dispatchedRuns = map[string]struct{}{}
			}
			nc.dispatchedRuns[dispatchedRunID] = struct{}{}
		}
	}
	r.mu.Unlock()

	clearDispatchedRun := func() {
		if dispatchedRunID == "" {
			return
		}
		r.mu.Lock()
		delete(nc.dispatchedRuns, dispatchedRunID)
		r.mu.Unlock()
	}

	defer func() {
		r.mu.Lock()
		delete(r.pending, reqID)
		r.mu.Unlock()
	}()

	if err := nc.writeJSON(env); err != nil {
		clearDispatchedRun()
		nc.closeConn()
		return fmt.Errorf("send %s to %s: %w", method, nodeID, err)
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultRPCTimeout)
		defer cancel()
	}

	select {
	case <-ctx.Done():
		clearDispatchedRun()
		return ctx.Err()
	case <-nc.disconnected:
		return fmt.Errorf("%w: %s disconnected during %s", ErrNodeOffline, nodeID, method)
	case reply := <-respCh:
		if reply.Error != nil {
			clearDispatchedRun()
			return reply.Error
		}
		if resp != nil && len(reply.Payload) > 0 {
			if err := json.Unmarshal(reply.Payload, resp); err != nil {
				return fmt.Errorf("decode %s response from %s: %w", method, nodeID, err)
			}
		}
		return nil
	}
}

func (r *Registry) handleInboundEnvelope(ctx context.Context, nc *nodeConn, env Envelope) {
	r.mu.RLock()
	current := r.conns[nc.nodeID] == nc
	r.mu.RUnlock()
	if !current {
		return
	}
	switch env.Type {
	case EnvelopeResp:
		if env.ID == "" {
			return
		}
		r.mu.Lock()
		ch := r.pending[env.ID]
		if ch != nil {
			delete(r.pending, env.ID)
		}
		r.mu.Unlock()
		if ch != nil {
			select {
			case ch <- env:
			default:
			}
		}
	case EnvelopePing:
		if pong, err := NewEnvelope(EnvelopePong, env.ID, "", nc.nodeID, nil, nil); err == nil {
			_ = nc.writeJSON(pong)
		}
	case EnvelopeEvent:
		switch env.Method {
		case MethodRunStream:
			var ev team.RunStreamEvent
			if len(env.Payload) > 0 && json.Unmarshal(env.Payload, &ev) == nil {
				r.mu.Lock()
				if r.conns[nc.nodeID] != nc {
					r.mu.Unlock()
					return
				}
				if _, owned := nc.dispatchedRuns[ev.RunID]; !owned {
					r.mu.Unlock()
					return
				}
				if ev.Kind == "exit" {
					delete(nc.dispatchedRuns, ev.RunID)
				}
				handler := r.onRunStream
				r.mu.Unlock()
				if handler != nil {
					handler(nc.nodeID, ev)
				}
			}
		case MethodSessionEvents:
			r.HandleSessionEvent(nc, env)
		case MethodSessionDisconnect:
			r.HandleSessionDisconnect(nc, env)
		case MethodSessionHello:
			r.handleSessionHello(nc, env)
		case MethodSessionCommandAck:
			r.handleSessionCommandAck(nc, env)
		}
	case EnvelopeReq:
		r.handleNodeRequest(ctx, nc, env)
	}
}

func (r *Registry) handleNodeRequest(ctx context.Context, nc *nodeConn, env Envelope) {
	var replyPayload any
	var rpcErr *RPCError
	var sendReply = true

	switch env.Method {
	case MethodNodeRegister:
		replyPayload, rpcErr, sendReply = r.handleNodeRegister(ctx, nc, env)
	case MethodNodeHeartbeat:
		replyPayload, rpcErr, sendReply = r.handleNodeHeartbeat(ctx, nc, env)
	default:
		rpcErr = &RPCError{Code: "UNKNOWN_METHOD", Message: "unsupported hub RPC method: " + env.Method}
	}

	if sendReply && env.ID != "" {
		if respEnv, err := NewEnvelope(EnvelopeResp, env.ID, env.Method, nc.nodeID, replyPayload, rpcErr); err == nil {
			_ = nc.writeJSON(respEnv)
		}
	}
}

func (r *Registry) handleNodeRegister(ctx context.Context, nc *nodeConn, env Envelope) (any, *RPCError, bool) {
	var reg RegisterPayload
	if len(env.Payload) > 0 {
		if err := json.Unmarshal(env.Payload, &reg); err != nil {
			return nil, &RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}, true
		}
	}
	effectiveProto := reg.ProtocolVersion
	if effectiveProto <= 0 {
		effectiveProto = env.V
	}
	if effectiveProto <= 0 {
		effectiveProto = 1
	}
	backendsJSON, _ := json.Marshal(reg.Backends)
	profilesJSON, _ := json.Marshal(reg.LocalProfiles)
	backendsDetailJSON, _ := json.Marshal(reg.BackendsDetail)
	profilesDetailJSON, _ := json.Marshal(reg.LocalProfilesDetail)
	if len(reg.Backends) == 0 {
		backendsJSON = []byte("[]")
	}
	if len(reg.LocalProfiles) == 0 {
		profilesJSON = []byte("{}")
	}
	if len(reg.BackendsDetail) == 0 {
		backendsDetailJSON = []byte("[]")
	}
	if len(reg.LocalProfilesDetail) == 0 {
		profilesDetailJSON = []byte("{}")
	}

	unlockDB := r.lockNodeDB(nc.nodeID)
	r.mu.RLock()
	stillCurrent := r.conns[nc.nodeID] == nc
	prevMeta, hasPrevMeta := r.nodeMeta[nc.nodeID]
	store := r.store
	hubVer := r.hubVersion
	hubFP := r.hubBuildFingerprint
	r.mu.RUnlock()
	if !stillCurrent {
		r.mu.Lock()
		r.markConnRegisteredLocked(nc.id)
		r.mu.Unlock()
		unlockDB()
		return nil, nil, false
	}

	var prevBootID, prevVersion, prevDisplayName string
	if hasPrevMeta {
		prevBootID = strings.TrimSpace(prevMeta.bootID)
		prevVersion = strings.TrimSpace(prevMeta.agentVersion)
		prevDisplayName = strings.TrimSpace(prevMeta.displayName)
	}
	if store != nil {
		if prevRec, err := store.GetNode(ctx, nc.nodeID); err == nil {
			if prevBootID == "" {
				prevBootID = strings.TrimSpace(prevRec.BootID)
			}
			if prevVersion == "" {
				prevVersion = strings.TrimSpace(prevRec.AgentVersion)
			}
			if prevDisplayName == "" {
				prevDisplayName = strings.TrimSpace(prevRec.DisplayName)
			}
		}
	}

	now := r.now()
	curBootID := strings.TrimSpace(reg.BootID)
	curVersion := strings.TrimSpace(reg.AgentVersion)
	curBuildFP := strings.TrimSpace(reg.BuildFingerprint)
	displayName := strings.TrimSpace(reg.DisplayName)
	meta := nodeIdentityMeta{
		os: reg.OS, arch: reg.Arch,
		agentVersion: curVersion, bootID: curBootID,
		buildFingerprint: curBuildFP, protocolVersion: effectiveProto,
	}

	if store != nil {
		upserted, err := store.UpsertNode(ctx, team.NodeRecord{
			ID:                      nc.nodeID,
			DisplayName:             displayName,
			OS:                      reg.OS,
			Arch:                    reg.Arch,
			Hostname:                reg.Hostname,
			AgentVersion:            curVersion,
			BootID:                  curBootID,
			BuildFingerprint:        curBuildFP,
			ProtocolVersion:         effectiveProto,
			DefaultWorkspaceRoot:    strings.TrimSpace(reg.DefaultWorkspaceRoot),
			InstallMode:             strings.TrimSpace(reg.InstallMode),
			ExecutablePath:          strings.TrimSpace(reg.ExecutablePath),
			BackendsJSON:            string(backendsJSON),
			LocalProfilesJSON:       string(profilesJSON),
			BackendsDetailJSON:      string(backendsDetailJSON),
			LocalProfilesDetailJSON: string(profilesDetailJSON),
			Status:                  team.NodeOnline,
			LastHeartbeatAt:         now,
		})
		if err != nil {
			unlockDB()
			return nil, &RPCError{Code: "STORE_ERROR", Message: err.Error()}, true
		}
		// A partial registration preserves the last reported version, platform
		// and build in the store. Use those same facts for the ACK and RPCs.
		meta.os, meta.arch = upserted.OS, upserted.Arch
		meta.agentVersion, meta.buildFingerprint = upserted.AgentVersion, upserted.BuildFingerprint
		if displayName == "" {
			displayName = strings.TrimSpace(upserted.DisplayName)
		}
	}

	r.mu.Lock()
	stillCurrent = r.conns[nc.nodeID] == nc
	var onlineHook func(string)
	var restartHook func(NodeRestartEvent)
	if stillCurrent {
		if r.nodeMeta == nil {
			r.nodeMeta = map[string]nodeIdentityMeta{}
		}
		resolvedName := displayName
		if resolvedName == "" {
			resolvedName = prevDisplayName
		}
		meta.displayName = resolvedName
		r.nodeMeta[nc.nodeID] = meta
		r.markConnRegisteredLocked(nc.id)
		onlineHook = r.onNodeOnline
		restartHook = r.onNodeRestart
		displayName = resolvedName
	}
	r.mu.Unlock()
	unlockDB()

	if !stillCurrent {
		return nil, nil, false
	}

	if displayName == "" {
		displayName = nc.nodeID
	}
	compat := ComputeNodeCompatibility(hubVer, hubFP, meta.nodeRecord(nc.nodeID))
	replyPayload := map[string]any{
		"status":           "ok",
		"node_id":          nc.nodeID,
		"protocol_version": ProtocolVersion,
		"compatibility":    compat.Status,
	}

	if onlineHook != nil {
		go onlineHook(nc.nodeID)
	}
	if prevBootID != "" && curBootID != "" && prevBootID != curBootID && restartHook != nil {
		ev := NodeRestartEvent{
			NodeID:          nc.nodeID,
			DisplayName:     displayName,
			PreviousVersion: prevVersion,
			CurrentVersion:  curVersion,
			VersionChanged:  prevVersion != "" && curVersion != "" && prevVersion != curVersion,
			PreviousBootID:  prevBootID,
			CurrentBootID:   curBootID,
			OccurredAt:      now,
		}
		go restartHook(ev)
	}
	return replyPayload, nil, true
}

func (r *Registry) handleNodeHeartbeat(ctx context.Context, nc *nodeConn, env Envelope) (any, *RPCError, bool) {
	var hb HeartbeatPayload
	if len(env.Payload) > 0 {
		if err := json.Unmarshal(env.Payload, &hb); err != nil {
			return nil, &RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}, true
		}
	}
	var backendsJSON, profilesJSON, backendsDetailJSON, profilesDetailJSON string
	if hb.Backends != nil {
		raw, _ := json.Marshal(hb.Backends)
		backendsJSON = string(raw)
	}
	if hb.LocalProfiles != nil {
		raw, _ := json.Marshal(hb.LocalProfiles)
		profilesJSON = string(raw)
	}
	if hb.BackendsDetail != nil {
		raw, _ := json.Marshal(hb.BackendsDetail)
		backendsDetailJSON = string(raw)
	}
	if hb.LocalProfilesDetail != nil {
		raw, _ := json.Marshal(hb.LocalProfilesDetail)
		profilesDetailJSON = string(raw)
	}

	unlockDB := r.lockNodeDB(nc.nodeID)
	r.mu.RLock()
	stillCurrent := r.conns[nc.nodeID] == nc
	store := r.store
	r.mu.RUnlock()
	if !stillCurrent {
		unlockDB()
		return nil, nil, false
	}

	now := r.now()
	if store != nil {
		err := store.UpdateNodeHeartbeatDetails(ctx, nc.nodeID, team.NodeHeartbeatUpdate{
			BackendsJSON:            backendsJSON,
			LocalProfilesJSON:       profilesJSON,
			BackendsDetailJSON:      backendsDetailJSON,
			LocalProfilesDetailJSON: profilesDetailJSON,
			AgentVersion:            strings.TrimSpace(hb.AgentVersion),
			BootID:                  strings.TrimSpace(hb.BootID),
			BuildFingerprint:        strings.TrimSpace(hb.BuildFingerprint),
			ProtocolVersion:         hb.ProtocolVersion,
			DefaultWorkspaceRoot:    strings.TrimSpace(hb.DefaultWorkspaceRoot),
			InstallMode:             strings.TrimSpace(hb.InstallMode),
			ExecutablePath:          strings.TrimSpace(hb.ExecutablePath),
			HeartbeatAt:             now,
		})
		if err != nil {
			unlockDB()
			return nil, &RPCError{Code: "HEARTBEAT_REJECTED", Message: err.Error()}, true
		}
	}

	r.mu.Lock()
	if r.conns[nc.nodeID] == nc {
		if r.nodeMeta == nil {
			r.nodeMeta = map[string]nodeIdentityMeta{}
		}
		meta := r.nodeMeta[nc.nodeID]
		if v := strings.TrimSpace(hb.AgentVersion); v != "" {
			meta.agentVersion = v
		}
		if b := strings.TrimSpace(hb.BootID); b != "" {
			meta.bootID = b
		}
		if fp := strings.TrimSpace(hb.BuildFingerprint); fp != "" {
			meta.buildFingerprint = fp
		}
		if hb.ProtocolVersion > 0 {
			meta.protocolVersion = hb.ProtocolVersion
		}
		r.nodeMeta[nc.nodeID] = meta
	}
	r.mu.Unlock()
	unlockDB()
	return map[string]any{"status": "ok"}, nil, true
}

func (r *Registry) markConnRegisteredLocked(connID uint64) {
	if r.connReg == nil {
		return
	}
	if state := r.connReg[connID]; state != nil {
		if !state.registered {
			state.registered = true
			close(state.done)
		}
		delete(r.connReg, connID)
	}
	if len(r.connReg) > 32 {
		active := make(map[uint64]struct{}, len(r.conns))
		for _, nc := range r.conns {
			active[nc.id] = struct{}{}
		}
		for id := range r.connReg {
			if _, ok := active[id]; !ok {
				delete(r.connReg, id)
			}
		}
	}
}

func (r *Registry) RunHeartbeatReaper(ctx context.Context, interval time.Duration) {
	if r == nil {
		return
	}
	if interval <= 0 {
		interval = DefaultReapInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.ReapStale(ctx)
		}
	}
}

func (r *Registry) ReapStale(ctx context.Context) []string {
	if r == nil {
		return nil
	}
	cutoff := r.now().Add(-r.heartbeatTimeout)
	var expired []*nodeConn
	r.mu.RLock()
	for _, nc := range r.conns {
		if nc.lastSeen.Before(cutoff) {
			expired = append(expired, nc)
		}
	}
	r.mu.RUnlock()

	for _, nc := range expired {
		log.Printf("nodehub: reaping stale node=%s conn=%d lastSeen=%s cutoff=%s", nc.nodeID, nc.id, nc.lastSeen.UTC().Format(time.RFC3339), cutoff.UTC().Format(time.RFC3339))
		nc.closeConn()
	}
	if r.store == nil {
		return nil
	}
	marked, err := r.store.MarkStaleNodesOffline(ctx, cutoff)
	if err != nil {
		log.Printf("nodehub reap stale nodes: %v", err)
		return nil
	}
	return marked
}

func (r *Registry) CloseAll() {
	if r == nil {
		return
	}
	type closeItem struct {
		nodeID      string
		nc          *nodeConn
		runIDs      []string
		offlineHook func(string, []string)
	}
	r.mu.Lock()
	items := make([]closeItem, 0, len(r.conns))
	for nodeID, nc := range r.conns {
		runIDs, offlineHook := r.takeDisconnectedRunsLocked(nc)
		items = append(items, closeItem{nodeID: nodeID, nc: nc, runIDs: runIDs, offlineHook: offlineHook})
	}
	r.conns = map[string]*nodeConn{}
	r.mu.Unlock()
	for _, item := range items {
		item.nc.closeConn()
		r.markNodeOfflineIfDisconnected(item.nodeID)
		if item.offlineHook != nil {
			go item.offlineHook(item.nodeID, item.runIDs)
		}
	}
}
