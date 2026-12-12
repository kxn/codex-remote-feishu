package nodehub

import (
	"context"
	"errors"
	"log"
	"sort"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

// Called under the registry lock so reconnect cannot add new executions to an
// old connection's immutable offline event. Runtime callbacks run after unlock.
func (r *Registry) takeDisconnectedRunsLocked(nc *nodeConn) ([]string, func(string, []string)) {
	if nc == nil || nc.offlineNotified {
		return nil, nil
	}
	nc.offlineNotified = true
	runIDs := make([]string, 0, len(nc.dispatchedRuns))
	for runID := range nc.dispatchedRuns {
		runIDs = append(runIDs, runID)
	}
	sort.Strings(runIDs)
	return runIDs, r.onNodeOffline
}

// Serializing this write per-node with connection replacement prevents an old
// close from overwriting a freshly registered node's online state without holding
// the global registry lock across blocking SQLite I/O.
func (r *Registry) markNodeOfflineIfDisconnected(nodeID string) {
	if r.store == nil {
		return
	}
	unlockDB := r.lockNodeDB(nodeID)
	defer unlockDB()
	r.mu.RLock()
	_, reconnected := r.conns[nodeID]
	r.mu.RUnlock()
	if reconnected {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := r.store.MarkNodeStatus(ctx, nodeID, team.NodeOffline); err != nil && !errors.Is(err, team.ErrNotFound) {
		log.Printf("nodehub mark offline (%s): %v", nodeID, err)
	}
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
	var runIDs []string
	var offlineHook func(string, []string)
	if nc != nil {
		delete(r.conns, normalized)
		runIDs, offlineHook = r.takeDisconnectedRunsLocked(nc)
	}
	r.mu.Unlock()
	if nc != nil {
		nc.closeConn()
		r.markNodeOfflineIfDisconnected(normalized)
		if offlineHook != nil {
			go offlineHook(normalized, runIDs)
		}
	}
}

func (r *Registry) ServeWSConn(ctx context.Context, nodeID string, conn *websocket.Conn) {
	if r == nil || conn == nil {
		return
	}
	nodeID = team.NormalizeNodeID(nodeID)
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
	var prevRuns []string
	var offlineHook func(string, []string)
	if prev != nil {
		prevRuns, offlineHook = r.takeDisconnectedRunsLocked(prev)
	}
	r.mu.Unlock()

	if prev != nil {
		log.Printf("nodehub: replacing connection for node=%s oldConn=%d newConn=%d", nodeID, prev.id, nc.id)
		prev.closeConn()
		if offlineHook != nil {
			go offlineHook(nodeID, prevRuns)
		}
	} else {
		log.Printf("nodehub: node=%s WS connected conn=%d", nodeID, nc.id)
	}

	defer func() {
		r.unregisterIfCurrent(nodeID, nc.id)
		nc.closeConn()
	}()

	readTimeout := time.Duration(0)
	if r.heartbeatTimeout > 0 {
		readTimeout = r.heartbeatTimeout + 15*time.Second
	}
	refreshReadDeadline := func() {
		if readTimeout > 0 {
			_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		}
	}
	refreshReadDeadline()
	conn.SetPongHandler(func(string) error {
		r.touchLastSeen(nodeID, nc.id)
		refreshReadDeadline()
		return nil
	})
	prevPingHandler := conn.PingHandler()
	conn.SetPingHandler(func(appData string) error {
		r.touchLastSeen(nodeID, nc.id)
		refreshReadDeadline()
		if prevPingHandler != nil {
			return prevPingHandler(appData)
		}
		return nil
	})

	go func() {
		pingTicker := time.NewTicker(defaultWSPingInterval)
		defer pingTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				nc.closeConn()
				return
			case <-nc.disconnected:
				return
			case <-pingTicker.C:
				if err := nc.writeControlPing(time.Now().Add(defaultWSWriteTimeout)); err != nil {
					log.Printf("nodehub: node=%s ping failed conn=%d: %v", nodeID, nc.id, err)
					nc.closeConn()
					return
				}
			}
		}
	}()

	for {
		var env Envelope
		if err := conn.ReadJSON(&env); err != nil {
			log.Printf("nodehub: node=%s WS disconnected conn=%d: %v", nodeID, nc.id, err)
			return
		}
		refreshReadDeadline()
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
	var runIDs []string
	var offlineHook func(string, []string)
	if isCurrent {
		delete(r.conns, nodeID)
		runIDs, offlineHook = r.takeDisconnectedRunsLocked(cur)
	}
	r.mu.Unlock()

	if isCurrent {
		r.markNodeOfflineIfDisconnected(nodeID)
		if offlineHook != nil {
			go offlineHook(nodeID, runIDs)
		}
	}
}
