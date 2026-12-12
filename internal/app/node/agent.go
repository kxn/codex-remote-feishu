package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
)

type PairOptions struct {
	HubBaseURL            string
	PairingToken          string
	NodeID                string
	DisplayName           string
	ConfigPath            string
	TLSInsecureSkipVerify bool
	AgentVersion          string
}

func Pair(ctx context.Context, opts PairOptions) (NodeConfig, error) {
	hubURL := strings.TrimRight(strings.TrimSpace(opts.HubBaseURL), "/")
	token := strings.TrimSpace(opts.PairingToken)
	nodeID := strings.TrimSpace(opts.NodeID)
	if hubURL == "" || token == "" {
		return NodeConfig{}, fmt.Errorf("hub URL and pairing token are required")
	}
	caps := DiscoverCapabilitiesWithOptions(ctx, nodeID, opts.AgentVersion, DiscoverOptions{
		ForceProbe: true,
	})
	reqPayload := nodehub.PairRequest{
		PairingToken:         token,
		NodeID:               nodeID,
		DisplayName:          strings.TrimSpace(opts.DisplayName),
		OS:                   caps.OS,
		Arch:                 caps.Arch,
		Hostname:             caps.Hostname,
		AgentVersion:         caps.AgentVersion,
		BootID:               BootID(),
		BuildFingerprint:     caps.BuildFingerprint,
		ProtocolVersion:      nodehub.ProtocolVersion,
		DefaultWorkspaceRoot: caps.DefaultWorkspaceRoot,
		InstallMode:          caps.InstallMode,
		ExecutablePath:       caps.ExecutablePath,
		Backends:             caps.Backends,
		LocalProfiles:        caps.LocalProfiles,
		BackendsDetail:       caps.BackendsDetail,
		LocalProfilesDetail:  caps.LocalProfilesDetail,
	}
	body, err := json.Marshal(reqPayload)
	if err != nil {
		return NodeConfig{}, err
	}

	httpClient := newHTTPClient(opts.TLSInsecureSkipVerify, 15*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hubURL+nodehub.PairPath, bytes.NewReader(body))
	if err != nil {
		return NodeConfig{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return NodeConfig{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var errBody map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&errBody)
		return NodeConfig{}, fmt.Errorf("pairing failed (%d): %v", resp.StatusCode, errBody)
	}
	var paired nodehub.PairResponse
	if err := json.NewDecoder(resp.Body).Decode(&paired); err != nil {
		return NodeConfig{}, fmt.Errorf("decode pairing response: %w", err)
	}

	cfg := NodeConfig{
		NodeID:                paired.NodeID,
		DisplayName:           strings.TrimSpace(opts.DisplayName),
		HubBaseURL:            hubURL,
		NodeSecret:            paired.NodeSecret,
		TLSInsecureSkipVerify: opts.TLSInsecureSkipVerify,
	}.Normalized(opts.ConfigPath)
	if err := SaveNodeConfig(opts.ConfigPath, cfg); err != nil {
		return NodeConfig{}, err
	}
	return cfg, nil
}

type Agent struct {
	cfg                NodeConfig
	agentVersion       string
	runMgr             *RunManager
	sessionMgr         *SessionManager
	catalogSvc         *CatalogService
	fsSvc              *FSService
	previewStore       *PreviewStore
	portAllowlist      *PortAllowlist
	writeMu            sync.Mutex
	discoverFn         func(context.Context, string, string, DiscoverOptions) team.NodeCapabilitySummary
	capRefreshInterval time.Duration
}

const (
	wsWriteTimeout           = 10 * time.Second
	minWSReadTimeout         = 45 * time.Second
	defaultCapRefreshSeconds = 120
)

func NewAgent(cfg NodeConfig, agentVersion string) *Agent {
	normalized := cfg.Normalized("")
	runMgr := NewRunManager(normalized, nil)
	sessionMgr := NewSessionManager(normalized, runMgr, SessionCallbacks{})
	return &Agent{
		cfg:           normalized,
		agentVersion:  strings.TrimSpace(agentVersion),
		runMgr:        runMgr,
		sessionMgr:    sessionMgr,
		catalogSvc:    NewCatalogService(log.Printf),
		fsSvc:         NewFSService(normalized),
		previewStore:  NewPreviewStore(normalized.StateDir),
		portAllowlist: NewPortAllowlist(),
	}
}

func (a *Agent) SessionManager() *SessionManager {
	if a == nil {
		return nil
	}
	return a.sessionMgr
}

func (a *Agent) ActiveSessionCount() int {
	if a == nil || a.sessionMgr == nil {
		return 0
	}
	return a.sessionMgr.ActiveCount()
}

func (a *Agent) SetExecutor(exec RunExecutor) {
	if a != nil && a.runMgr != nil {
		a.runMgr.SetExecutor(exec)
	}
}

func (a *Agent) PortAllowlist() *PortAllowlist {
	if a == nil {
		return nil
	}
	return a.portAllowlist
}

func (a *Agent) RunManager() *RunManager {
	if a == nil {
		return nil
	}
	return a.runMgr
}

func (a *Agent) Run(ctx context.Context) error {
	if a != nil && a.previewStore != nil {
		_, _ = a.previewStore.Cleanup(nodehub.PreviewCacheCleanupRequest{})
		cleanupCtx, stopCleanup := context.WithCancel(ctx)
		defer stopCleanup()
		go func() {
			ticker := time.NewTicker(previewStoreAutoCleanupInterval)
			defer ticker.Stop()
			for {
				select {
				case <-cleanupCtx.Done():
					return
				case <-ticker.C:
					_, _ = a.previewStore.Cleanup(nodehub.PreviewCacheCleanupRequest{})
				}
			}
		}()
	}
	defer func() {
		if a != nil && a.sessionMgr != nil {
			a.sessionMgr.CloseAll()
		}
		if a != nil && a.runMgr != nil {
			a.runMgr.CancelAll()
			a.runMgr.WaitAll()
		}
	}()
	if a != nil && a.sessionMgr != nil {
		a.sessionMgr.ReapOrphanedSessions()
	}
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := a.connectAndServeOnceWithHooks(ctx, func() {
			backoff = time.Second
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			log.Printf("node %s reconnecting in %s after error: %v", a.cfg.NodeID, backoff, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func (a *Agent) discoverCapabilities(ctx context.Context, opts DiscoverOptions) team.NodeCapabilitySummary {
	if a != nil && a.discoverFn != nil {
		return a.discoverFn(ctx, a.cfg.NodeID, a.agentVersion, opts)
	}
	return DiscoverCapabilitiesWithOptions(ctx, a.cfg.NodeID, a.agentVersion, opts)
}

func (a *Agent) connectAndServeOnce(ctx context.Context) error {
	return a.connectAndServeOnceWithHooks(ctx, nil)
}

func (a *Agent) connectAndServeOnceWithHooks(ctx context.Context, onHealthy func()) error {
	wsURL := hubWSURL(a.cfg.HubBaseURL) + nodehub.WSPath
	netDialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 15 * time.Second,
	}
	dialer := websocket.Dialer{
		HandshakeTimeout: 15 * time.Second,
		NetDialContext:   netDialer.DialContext,
	}
	if a.cfg.TLSInsecureSkipVerify {
		dialer.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	headers := http.Header{}
	headers.Set(nodehub.HeaderNodeID, a.cfg.NodeID)
	headers.Set(nodehub.HeaderAuthorization, "Bearer "+a.cfg.NodeSecret)

	conn, _, err := dialer.DialContext(ctx, wsURL, headers)
	if err != nil {
		return err
	}
	defer conn.Close()

	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()

	go func() {
		<-connCtx.Done()
		_ = conn.Close()
	}()

	hbSec := a.cfg.HeartbeatIntervalSec
	if hbSec <= 0 {
		hbSec = DefaultHeartbeatSec
	}
	hbInterval := time.Duration(hbSec) * time.Second
	readTimeout := 3 * hbInterval
	if readTimeout < minWSReadTimeout {
		readTimeout = minWSReadTimeout
	}
	refreshReadDeadline := func() {
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
	}
	refreshReadDeadline()
	conn.SetPongHandler(func(string) error {
		refreshReadDeadline()
		return nil
	})
	prevPingHandler := conn.PingHandler()
	conn.SetPingHandler(func(appData string) error {
		refreshReadDeadline()
		if prevPingHandler != nil {
			return prevPingHandler(appData)
		}
		return nil
	})

	if a.sessionMgr != nil {
		a.sessionMgr.SetCallbacks(SessionCallbacks{
			OnHello: func(hello agentproto.Hello) {
				if frame, fErr := nodehub.NewEnvelope(nodehub.EnvelopeEvent, "", nodehub.MethodSessionHello, a.cfg.NodeID, hello, nil); fErr == nil {
					_ = a.writeJSON(conn, frame)
				}
			},
			OnEvent: func(_ string, batch agentproto.EventBatch) {
				if frame, fErr := nodehub.NewEnvelope(nodehub.EnvelopeEvent, "", nodehub.MethodSessionEvents, a.cfg.NodeID, batch, nil); fErr == nil {
					_ = a.writeJSON(conn, frame)
				}
			},
			OnCommandAck: func(ack agentproto.CommandAck) {
				if frame, fErr := nodehub.NewEnvelope(nodehub.EnvelopeEvent, "", nodehub.MethodSessionCommandAck, a.cfg.NodeID, ack, nil); fErr == nil {
					_ = a.writeJSON(conn, frame)
				}
			},
			OnDisconnect: func(sessionID, reason string) {
				if frame, fErr := nodehub.NewEnvelope(nodehub.EnvelopeEvent, "", nodehub.MethodSessionDisconnect, a.cfg.NodeID, nodehub.SessionDisconnectEvent{
					InstanceID: sessionID,
					Reason:     reason,
				}, nil); fErr == nil {
					_ = a.writeJSON(conn, frame)
				}
			},
		})
		defer func() {
			if a.sessionMgr != nil {
				a.sessionMgr.SetCallbacks(SessionCallbacks{})
				a.sessionMgr.CloseAllWithReason("hub_disconnected")
			}
		}()
	}

	caps := a.discoverCapabilities(connCtx, DiscoverOptions{
		ForceProbe:           true,
		DefaultWorkspaceRoot: a.cfg.WorkspaceRootDir,
	})
	var capsMu sync.RWMutex
	latestCaps := caps
	readCaps := func() team.NodeCapabilitySummary {
		capsMu.RLock()
		defer capsMu.RUnlock()
		return latestCaps
	}
	refreshInterval := a.capRefreshInterval
	if refreshInterval <= 0 {
		refreshInterval = defaultCapRefreshSeconds * time.Second
	}
	go func() {
		ticker := time.NewTicker(refreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
				refreshed := a.discoverCapabilities(connCtx, DiscoverOptions{
					DefaultWorkspaceRoot: a.cfg.WorkspaceRootDir,
				})
				capsMu.Lock()
				latestCaps = refreshed
				capsMu.Unlock()
			}
		}
	}()

	regEnv, err := nodehub.NewEnvelope(nodehub.EnvelopeReq, "reg-initial", nodehub.MethodNodeRegister, a.cfg.NodeID, nodehub.RegisterPayload{
		OS:                   caps.OS,
		Arch:                 caps.Arch,
		Hostname:             caps.Hostname,
		AgentVersion:         caps.AgentVersion,
		DisplayName:          a.cfg.DisplayName,
		BootID:               BootID(),
		BuildFingerprint:     caps.BuildFingerprint,
		ProtocolVersion:      nodehub.ProtocolVersion,
		DefaultWorkspaceRoot: caps.DefaultWorkspaceRoot,
		InstallMode:          caps.InstallMode,
		ExecutablePath:       caps.ExecutablePath,
		Backends:             caps.Backends,
		LocalProfiles:        caps.LocalProfiles,
		BackendsDetail:       caps.BackendsDetail,
		LocalProfilesDetail:  caps.LocalProfilesDetail,
	}, nil)
	if err != nil {
		return err
	}
	if err := a.writeJSON(conn, regEnv); err != nil {
		return err
	}
	log.Printf("node %s connected to %s (heartbeat=%s readTimeout=%s)", a.cfg.NodeID, wsURL, hbInterval, readTimeout)

	go a.heartbeatLoop(connCtx, cancelConn, conn, hbInterval, readCaps)

	var healthyOnce sync.Once
	for {
		var env nodehub.Envelope
		if err := conn.ReadJSON(&env); err != nil {
			return err
		}
		refreshReadDeadline()
		if onHealthy != nil && (env.Type != nodehub.EnvelopeResp || env.Error == nil) {
			healthyOnce.Do(onHealthy)
		}
		switch env.Type {
		case nodehub.EnvelopePing:
			if pong, pErr := nodehub.NewEnvelope(nodehub.EnvelopePong, env.ID, "", a.cfg.NodeID, nil, nil); pErr == nil {
				_ = a.writeJSON(conn, pong)
			}
		case nodehub.EnvelopeReq:
			go a.handleRPCRequest(connCtx, conn, env)
		}
	}
}

func (a *Agent) heartbeatLoop(
	ctx context.Context,
	cancelConn context.CancelFunc,
	conn *websocket.Conn,
	interval time.Duration,
	readCaps func() team.NodeCapabilitySummary,
) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var seq int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			seq++
			caps := readCaps()
			env, err := nodehub.NewEnvelope(nodehub.EnvelopeReq, fmt.Sprintf("hb-%d", seq), nodehub.MethodNodeHeartbeat, a.cfg.NodeID, nodehub.HeartbeatPayload{
				AgentVersion:         caps.AgentVersion,
				BootID:               BootID(),
				BuildFingerprint:     caps.BuildFingerprint,
				ProtocolVersion:      nodehub.ProtocolVersion,
				DefaultWorkspaceRoot: caps.DefaultWorkspaceRoot,
				InstallMode:          caps.InstallMode,
				ExecutablePath:       caps.ExecutablePath,
				Backends:             caps.Backends,
				LocalProfiles:        caps.LocalProfiles,
				BackendsDetail:       caps.BackendsDetail,
				LocalProfilesDetail:  caps.LocalProfilesDetail,
				ActiveRuns:           a.runMgr.ActiveCount(),
				ActiveSessions:       a.ActiveSessionCount(),
			}, nil)
			if err != nil {
				continue
			}
			if err := a.writeJSON(conn, env); err != nil {
				log.Printf("node %s heartbeat write failed, closing connection: %v", a.cfg.NodeID, err)
				if cancelConn != nil {
					cancelConn()
				}
				return
			}
		}
	}
}

func (a *Agent) handleRPCRequest(ctx context.Context, conn *websocket.Conn, env nodehub.Envelope) {
	var respPayload any
	var rpcErr *nodehub.RPCError

	switch env.Method {
	case nodehub.MethodRoleKitInspect, nodehub.MethodRoleKitDelete:
		respPayload, rpcErr = a.handleRoleKitRequest(env)
	case nodehub.MethodNodeDoctor:
		rep := RunDoctor(ctx, a.cfg, a.agentVersion)
		respPayload = rep
	case nodehub.MethodWorkspaceValidate:
		var req struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			probe, pErr := ValidateWorkspaceLocal(ctx, req.Path)
			if pErr != nil {
				rpcErr = &nodehub.RPCError{Code: "VALIDATE_FAILED", Message: pErr.Error()}
			} else {
				respPayload = probe
			}
		}
	case nodehub.MethodProcs:
		procs := a.runMgr.ListProcs()
		if a.sessionMgr != nil {
			procs = append(procs, a.sessionMgr.ListProcs()...)
		}
		respPayload = procs
	case nodehub.MethodRunPrepare:
		var req team.PrepareRunRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			res, pErr := PrepareRunContext(ctx, a.cfg, req)
			if pErr != nil {
				code := "PREPARE_FAILED"
				if strings.Contains(pErr.Error(), ErrOAuthDispatchForbidden.Error()) {
					code = ErrOAuthDispatchForbidden.Error()
				}
				rpcErr = &nodehub.RPCError{Code: code, Message: pErr.Error()}
			} else {
				respPayload = res
			}
		}
	case nodehub.MethodRunStart:
		var req team.RunDispatchRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			_, _, sErr := a.runMgr.StartRun(ctx, req, func(ev team.RunStreamEvent) {
				if frame, fErr := nodehub.NewEnvelope(nodehub.EnvelopeEvent, "", nodehub.MethodRunStream, a.cfg.NodeID, ev, nil); fErr == nil {
					_ = a.writeJSON(conn, frame)
				}
			})
			if sErr != nil {
				code := "RUN_START_FAILED"
				if strings.Contains(sErr.Error(), ErrOAuthDispatchForbidden.Error()) {
					code = ErrOAuthDispatchForbidden.Error()
				}
				rpcErr = &nodehub.RPCError{Code: code, Message: sErr.Error()}
			} else {
				respPayload = map[string]any{"accepted": true, "run_id": req.RunID}
			}
		}
	case nodehub.MethodRunCancel:
		var req struct {
			RunID  string `json:"run_id"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			canceled := a.runMgr.CancelRun(req.RunID, req.Reason)
			respPayload = map[string]any{"canceled": canceled, "run_id": req.RunID}
		}
	case nodehub.MethodPreviewFetchRefs:
		var req team.PreviewFetchRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			res, fErr := FetchPreviewRefs(ctx, a.cfg, req)
			if fErr != nil {
				rpcErr = &nodehub.RPCError{Code: "PREVIEW_FETCH_FAILED", Message: fErr.Error()}
			} else {
				respPayload = res
			}
		}
	case nodehub.MethodGitVerify:
		var req team.GitVerifyRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			res, vErr := RunGitVerify(ctx, req)
			if vErr != nil {
				rpcErr = &nodehub.RPCError{Code: "GIT_VERIFY_FAILED", Message: vErr.Error()}
			} else {
				respPayload = res
			}
		}
	case nodehub.MethodGitBootstrap:
		var req team.GitBootstrapRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			res, bErr := BootstrapRemoteGitRepo(ctx, a.cfg, req)
			if bErr != nil {
				rpcErr = &nodehub.RPCError{Code: "GIT_BOOTSTRAP_FAILED", Message: bErr.Error()}
			} else {
				respPayload = res
			}
		}
	case nodehub.MethodSeedPackage:
		var req team.SeedPackageRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			res, sErr := PackageAndUploadSeed(ctx, a.cfg, req)
			if sErr != nil {
				rpcErr = &nodehub.RPCError{Code: "SEED_PACKAGE_FAILED", Message: sErr.Error()}
			} else {
				respPayload = res
			}
		}
	case nodehub.MethodLogsTail:
		var req team.LogTailRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			lines, lErr := TailLogs(a.cfg, req)
			if lErr != nil {
				rpcErr = &nodehub.RPCError{Code: "LOGS_TAIL_FAILED", Message: lErr.Error()}
			} else {
				respPayload = map[string]any{"lines": lines}
			}
		}
	case nodehub.MethodRunBundle:
		var req struct {
			RunID string `json:"run_id"`
		}
		if len(env.Payload) > 0 {
			_ = json.Unmarshal(env.Payload, &req)
		}
		ref, bErr := ExportRunBundle(ctx, a.cfg, a.runMgr, a.agentVersion, req.RunID)
		if bErr != nil {
			rpcErr = &nodehub.RPCError{Code: "RUN_BUNDLE_FAILED", Message: bErr.Error()}
		} else {
			respPayload = ref
		}
	case nodehub.MethodHTTPProxy:
		var req nodehub.HTTPProxyRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			rpcErr = &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
		} else {
			res, pErr := HandleHTTPProxy(ctx, a.portAllowlist, req)
			if pErr != nil {
				code := "HTTP_PROXY_FAILED"
				if strings.Contains(pErr.Error(), ErrPortNotAllowed.Error()) {
					code = ErrPortNotAllowed.Error()
				}
				rpcErr = &nodehub.RPCError{Code: code, Message: pErr.Error()}
			} else {
				respPayload = res
			}
		}
	case nodehub.MethodSessionStartHeadless:
		respPayload, rpcErr = a.sessionMgr.HandleStartSessionRPC(ctx, env.Payload)
	case nodehub.MethodSessionKillHeadless:
		respPayload, rpcErr = a.sessionMgr.HandleKillSessionRPC(ctx, env.Payload)
	case nodehub.MethodSessionCommand:
		respPayload, rpcErr = a.sessionMgr.HandleSessionCommandRPC(ctx, env.Payload)
	case nodehub.MethodCatalogWorkspaces:
		respPayload, rpcErr = a.catalogSvc.HandleCatalogWorkspacesRPC(ctx, env.Payload)
	case nodehub.MethodCatalogThreads:
		respPayload, rpcErr = a.catalogSvc.HandleCatalogThreadsRPC(ctx, env.Payload)
	case nodehub.MethodFSList:
		respPayload, rpcErr = a.fsSvc.HandleFSListRPC(ctx, env.Payload)
	case nodehub.MethodGitImport:
		respPayload, rpcErr = a.fsSvc.HandleGitImportRPC(ctx, env.Payload)
	case nodehub.MethodGitWorktreeCreate:
		respPayload, rpcErr = a.fsSvc.HandleGitWorktreeCreateRPC(ctx, env.Payload)
	case nodehub.MethodFileStage:
		respPayload, rpcErr = a.fsSvc.HandleFileStageRPC(ctx, env.Payload)
	case nodehub.MethodFileExport:
		respPayload, rpcErr = a.fsSvc.HandleFileExportRPC(ctx, env.Payload)
	case nodehub.MethodPreviewSnapshot:
		respPayload, rpcErr = a.previewStore.HandlePreviewSnapshotRPC(ctx, env.Payload)
	case nodehub.MethodPreviewRead:
		respPayload, rpcErr = a.previewStore.HandlePreviewReadRPC(ctx, env.Payload)
	case nodehub.MethodPreviewCacheStatus:
		respPayload, rpcErr = a.previewStore.HandlePreviewCacheStatusRPC(ctx)
	case nodehub.MethodPreviewCacheCleanup:
		respPayload, rpcErr = a.previewStore.HandlePreviewCacheCleanupRPC(ctx, env.Payload)
	case nodehub.MethodNodeSelfUpgrade:
		respPayload, rpcErr = a.handleSelfUpgradeRPC(ctx, env.Payload)
	default:
		rpcErr = &nodehub.RPCError{Code: "NOT_IMPLEMENTED", Message: "method not implemented on node yet: " + env.Method}
	}

	if env.ID != "" {
		reply, err := nodehub.NewEnvelope(nodehub.EnvelopeResp, env.ID, env.Method, a.cfg.NodeID, respPayload, rpcErr)
		if err == nil {
			_ = a.writeJSON(conn, reply)
		}
	}
}

func (a *Agent) writeJSON(conn *websocket.Conn, v any) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return conn.WriteJSON(v)
}

func hubWSURL(httpBase string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(httpBase), "/")
	switch {
	case strings.HasPrefix(trimmed, "https://"):
		return "wss://" + strings.TrimPrefix(trimmed, "https://")
	case strings.HasPrefix(trimmed, "http://"):
		return "ws://" + strings.TrimPrefix(trimmed, "http://")
	default:
		return trimmed
	}
}

func newHTTPClient(insecure bool, timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}
