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
)

const (
	DefaultHeartbeatTimeout = 45 * time.Second
	DefaultReapInterval     = 10 * time.Second
	DefaultRPCTimeout       = 30 * time.Second
)

var (
	ErrNodeOffline = errors.New("nodehub: node is offline")
)

type nodeConn struct {
	id           uint64
	nodeID       string
	conn         *websocket.Conn
	writeMu      sync.Mutex
	connectedAt  time.Time
	lastSeen     time.Time
	closed       bool
	closeOnce    sync.Once
	disconnected chan struct{}
}

func (c *nodeConn) writeJSON(v any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.WriteJSON(v)
}

func (c *nodeConn) closeConn() {
	c.closeOnce.Do(func() {
		c.closed = true
		_ = c.conn.Close()
		close(c.disconnected)
	})
}

type Registry struct {
	store            *team.Store
	heartbeatTimeout time.Duration
	now              func() time.Time
	onRunStream      func(nodeID string, ev team.RunStreamEvent)
	onNodeOnline     func(nodeID string)
	onNodeOffline    func(nodeID string)

	mu      sync.RWMutex
	nextID  atomic.Uint64
	conns   map[string]*nodeConn
	pending map[string]chan Envelope
}

func NewRegistry(store *team.Store) *Registry {
	return &Registry{
		store:            store,
		heartbeatTimeout: DefaultHeartbeatTimeout,
		now:              func() time.Time { return time.Now().UTC() },
		conns:            map[string]*nodeConn{},
		pending:          map[string]chan Envelope{},
	}
}

func (r *Registry) SetRunStreamHandler(fn func(nodeID string, ev team.RunStreamEvent)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onRunStream = fn
}

func (r *Registry) SetNodeLifecycleHooks(onOnline, onOffline func(nodeID string)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onNodeOnline = onOnline
	r.onNodeOffline = onOffline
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

// Disconnect closes and removes any active WebSocket session for nodeID.
func (r *Registry) Disconnect(nodeID string) {
	if r == nil {
		return
	}
	normalized := team.NormalizeNodeID(nodeID)
	if normalized == team.LocalNodeID {
		return
	}
	r.mu.Lock()
	nc := r.conns[normalized]
	if nc != nil {
		delete(r.conns, normalized)
	}
	r.mu.Unlock()
	if nc != nil {
		nc.closeConn()
		r.mu.RLock()
		offlineHook := r.onNodeOffline
		r.mu.RUnlock()
		if offlineHook != nil {
			go offlineHook(normalized)
		}
	}
}

func (r *Registry) ServeWSConn(ctx context.Context, nodeID string, conn *websocket.Conn) {
	if r == nil || conn == nil {
		return
	}
	nodeID = strings.TrimSpace(nodeID)
	now := r.now()
	nc := &nodeConn{
		id:           r.nextID.Add(1),
		nodeID:       nodeID,
		conn:         conn,
		connectedAt:  now,
		lastSeen:     now,
		disconnected: make(chan struct{}),
	}

	r.mu.Lock()
	prev := r.conns[nodeID]
	r.conns[nodeID] = nc
	r.mu.Unlock()

	if prev != nil {
		prev.closeConn()
	}

	defer func() {
		r.unregisterIfCurrent(nodeID, nc.id)
		nc.closeConn()
	}()

	go func() {
		select {
		case <-ctx.Done():
			nc.closeConn()
		case <-nc.disconnected:
		}
	}()

	for {
		var env Envelope
		if err := conn.ReadJSON(&env); err != nil {
			return
		}
		r.touchLastSeen(nodeID, nc.id)
		r.handleInboundEnvelope(ctx, nc, env)
	}
}

func (r *Registry) touchLastSeen(nodeID string, connID uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.conns[nodeID]; ok && cur.id == connID {
		cur.lastSeen = r.now()
	}
}

func (r *Registry) unregisterIfCurrent(nodeID string, connID uint64) {
	r.mu.Lock()
	cur, ok := r.conns[nodeID]
	isCurrent := ok && cur.id == connID
	if isCurrent {
		delete(r.conns, nodeID)
	}
	r.mu.Unlock()

	if isCurrent {
		if r.store != nil {
			bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			if err := r.store.MarkNodeStatus(bgCtx, nodeID, team.NodeOffline); err != nil && !errors.Is(err, team.ErrNotFound) {
				log.Printf("nodehub mark offline (%s): %v", nodeID, err)
			}
			cancel()
		}
		r.mu.RLock()
		offlineHook := r.onNodeOffline
		r.mu.RUnlock()
		if offlineHook != nil {
			go offlineHook(nodeID)
		}
	}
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

	reqID := uuid.NewString()
	env, err := NewEnvelope(EnvelopeReq, reqID, method, nodeID, req, nil)
	if err != nil {
		return err
	}
	respCh := make(chan Envelope, 1)
	r.mu.Lock()
	r.pending[reqID] = respCh
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		delete(r.pending, reqID)
		r.mu.Unlock()
	}()

	if err := nc.writeJSON(env); err != nil {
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
		return ctx.Err()
	case <-nc.disconnected:
		return fmt.Errorf("%w: %s disconnected during %s", ErrNodeOffline, nodeID, method)
	case reply := <-respCh:
		if reply.Error != nil {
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
		if env.Method == MethodRunStream {
			var ev team.RunStreamEvent
			if len(env.Payload) > 0 && json.Unmarshal(env.Payload, &ev) == nil {
				r.mu.RLock()
				handler := r.onRunStream
				r.mu.RUnlock()
				if handler != nil {
					handler(nc.nodeID, ev)
				}
			}
		}
	case EnvelopeReq:
		r.handleNodeRequest(ctx, nc, env)
	}
}

func (r *Registry) handleNodeRequest(ctx context.Context, nc *nodeConn, env Envelope) {
	var replyPayload any
	var rpcErr *RPCError

	switch env.Method {
	case MethodNodeRegister:
		var reg RegisterPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &reg); err != nil {
				rpcErr = &RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
			}
		}
		if rpcErr == nil && r.store != nil {
			backendsJSON, _ := json.Marshal(reg.Backends)
			profilesJSON, _ := json.Marshal(reg.LocalProfiles)
			if len(reg.Backends) == 0 {
				backendsJSON = []byte("[]")
			}
			if len(reg.LocalProfiles) == 0 {
				profilesJSON = []byte("{}")
			}
			_, err := r.store.UpsertNode(ctx, team.NodeRecord{
				ID:                nc.nodeID,
				DisplayName:       reg.DisplayName,
				OS:                reg.OS,
				Arch:              reg.Arch,
				Hostname:          reg.Hostname,
				AgentVersion:      reg.AgentVersion,
				BackendsJSON:      string(backendsJSON),
				LocalProfilesJSON: string(profilesJSON),
				Status:            team.NodeOnline,
				LastHeartbeatAt:   r.now(),
			})
			if err != nil {
				rpcErr = &RPCError{Code: "STORE_ERROR", Message: err.Error()}
			} else {
				replyPayload = map[string]any{"status": "ok", "node_id": nc.nodeID}
				r.mu.RLock()
				onlineHook := r.onNodeOnline
				r.mu.RUnlock()
				if onlineHook != nil {
					go onlineHook(nc.nodeID)
				}
			}
		}
	case MethodNodeHeartbeat:
		var hb HeartbeatPayload
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &hb); err != nil {
				rpcErr = &RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
			}
		}
		if rpcErr == nil && r.store != nil {
			var backendsJSON, profilesJSON string
			if hb.Backends != nil {
				raw, _ := json.Marshal(hb.Backends)
				backendsJSON = string(raw)
			}
			if hb.LocalProfiles != nil {
				raw, _ := json.Marshal(hb.LocalProfiles)
				profilesJSON = string(raw)
			}
			if err := r.store.UpdateNodeHeartbeat(ctx, nc.nodeID, backendsJSON, profilesJSON, hb.AgentVersion, r.now()); err != nil {
				rpcErr = &RPCError{Code: "HEARTBEAT_REJECTED", Message: err.Error()}
			} else {
				replyPayload = map[string]any{"status": "ok"}
			}
		}
	default:
		rpcErr = &RPCError{Code: "UNKNOWN_METHOD", Message: "unsupported hub RPC method: " + env.Method}
	}

	if env.ID != "" {
		if respEnv, err := NewEnvelope(EnvelopeResp, env.ID, env.Method, nc.nodeID, replyPayload, rpcErr); err == nil {
			_ = nc.writeJSON(respEnv)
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
	r.mu.Lock()
	conns := make([]*nodeConn, 0, len(r.conns))
	for _, nc := range r.conns {
		conns = append(conns, nc)
	}
	r.conns = map[string]*nodeConn{}
	r.mu.Unlock()
	for _, nc := range conns {
		nc.closeConn()
	}
}
