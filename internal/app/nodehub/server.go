package nodehub

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

type Server struct {
	cfg             config.NodeHubSettings
	store           *team.Store
	pairing         *PairingManager
	registry        *Registry
	allowlist       *CIDRAllowlist
	teamToolHandler http.Handler
	upgrader        websocket.Upgrader
	mux             *http.ServeMux
	gitRelay        *GitRelay

	mountExchangeOnce sync.Once
	mountGitRelayOnce sync.Once

	mu       sync.Mutex
	listener net.Listener
	httpSrv  *http.Server
	cancel   context.CancelFunc
}

func NewServer(cfg config.NodeHubSettings, store *team.Store, teamToolHandler http.Handler) (*Server, error) {
	if err := config.ValidateNodeHubSettings(cfg); err != nil {
		return nil, err
	}
	allowlist, err := NewCIDRAllowlist(cfg.AllowedCIDRs)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:             cfg,
		store:           store,
		pairing:         NewPairingManager(),
		registry:        NewRegistry(store),
		allowlist:       allowlist,
		teamToolHandler: teamToolHandler,
		upgrader: websocket.Upgrader{
			CheckOrigin: func(*http.Request) bool { return true },
		},
		mux: http.NewServeMux(),
	}
	s.registerRoutes()
	return s, nil
}

func (s *Server) Mux() *http.ServeMux                              { return s.mux }
func (s *Server) Pairing() *PairingManager                         { return s.pairing }
func (s *Server) Registry() *Registry                              { return s.registry }
func (s *Server) Settings() config.NodeHubSettings                 { return s.cfg }
func (s *Server) WrapNodeAuth(h http.HandlerFunc) http.HandlerFunc { return s.withNodeAuth(h) }
func (s *Server) GitRelay() *GitRelay                              { return s.gitRelay }

// AttachExchangeRoutes registers Exchange HTTP routes once on the nodehub mux.
func (s *Server) AttachExchangeRoutes(mount func(*http.ServeMux, func(http.HandlerFunc) http.HandlerFunc)) {
	if s == nil || mount == nil {
		return
	}
	s.mountExchangeOnce.Do(func() {
		mount(s.mux, s.withNodeAuth)
	})
}

// AttachGitRelay stores and mounts the Hub Bare Git Relay routes once on the nodehub mux.
func (s *Server) AttachGitRelay(relay *GitRelay) {
	if s == nil || relay == nil {
		return
	}
	s.mu.Lock()
	s.gitRelay = relay
	s.mu.Unlock()
	s.mountGitRelayOnce.Do(func() {
		relay.MountRoutes(s.mux, s.withNodeAuth)
	})
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("POST "+PairPath, s.withCIDR(s.handlePair))
	s.mux.HandleFunc("GET "+HealthPath, s.withNodeAuth(s.handleHealth))
	s.mux.HandleFunc("GET "+WSPath, s.withNodeAuth(s.handleWS))
	s.mux.HandleFunc(TeamAPIPrefix, s.withCIDR(s.handleTeamProxy))
	s.MountDistributionRoutes()
}

func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

func (s *Server) BaseURL() string {
	addr := s.Addr()
	if addr == "" {
		host := strings.TrimSpace(s.cfg.BindHost)
		if host == "" {
			host = "127.0.0.1"
		}
		port := s.cfg.Port
		if port <= 0 {
			port = 9580
		}
		addr = net.JoinHostPort(host, fmt.Sprintf("%d", port))
	}
	scheme := "http"
	if s.cfg.TLS.Enabled {
		scheme = "https"
	}
	return scheme + "://" + addr
}

func (s *Server) Bind() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return nil
	}
	addr := net.JoinHostPort(strings.TrimSpace(s.cfg.BindHost), fmt.Sprintf("%d", s.cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if s.cfg.TLS.Enabled {
		cert, err := tls.LoadX509KeyPair(s.cfg.TLS.CertFile, s.cfg.TLS.KeyFile)
		if err != nil {
			_ = ln.Close()
			return fmt.Errorf("load nodeHub TLS keypair: %w", err)
		}
		ln = tls.NewListener(ln, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		})
	}
	s.listener = ln
	s.httpSrv = &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return nil
}

func (s *Server) Serve(ctx context.Context) error {
	if err := s.Bind(); err != nil {
		return err
	}
	s.mu.Lock()
	ln := s.listener
	srv := s.httpSrv
	serveCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()

	go s.registry.RunHeartbeatReaper(serveCtx, DefaultReapInterval)
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	cancel := s.cancel
	srv := s.httpSrv
	s.cancel = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if s.registry != nil {
		s.registry.CloseAll()
	}
	if srv != nil {
		return srv.Shutdown(ctx)
	}
	return nil
}

func (s *Server) withCIDR(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.allowlist.AllowRemoteAddr(r.RemoteAddr) {
			writeNodeJSON(w, http.StatusForbidden, map[string]any{
				"error":   "cidr_forbidden",
				"message": "remote IP not in nodeHub allowedCIDRs",
			})
			return
		}
		next(w, r)
	}
}

func (s *Server) withNodeAuth(next http.HandlerFunc) http.HandlerFunc {
	return s.withCIDR(func(w http.ResponseWriter, r *http.Request) {
		nodeID := strings.TrimSpace(r.Header.Get(HeaderNodeID))
		if nodeID == "" {
			nodeID = strings.TrimSpace(r.URL.Query().Get("node_id"))
		}
		secret := parseBearerToken(r.Header.Get(HeaderAuthorization))
		if nodeID == "" || secret == "" || s.store == nil {
			writeNodeJSON(w, http.StatusUnauthorized, map[string]any{
				"error":   "unauthorized",
				"message": "missing X-Node-ID or Bearer node secret",
			})
			return
		}
		if _, ok, err := s.store.VerifyNodeSecret(r.Context(), nodeID, HashNodeSecret(secret)); err != nil {
			writeNodeJSON(w, http.StatusInternalServerError, map[string]any{"error": "store_error"})
			return
		} else if !ok {
			writeNodeJSON(w, http.StatusUnauthorized, map[string]any{
				"error":   "unauthorized",
				"message": "invalid node credentials or node disabled",
			})
			return
		}
		next(w, r)
	})
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	var req PairRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeNodeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request", "message": err.Error()})
		return
	}
	rec, ok := s.pairing.Consume(req.PairingToken)
	if !ok {
		writeNodeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_pairing_token", "message": "pairing token invalid or expired"})
		return
	}
	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID == "" {
		nodeID = strings.TrimSpace(rec.HintNodeID)
	}
	if nodeID == "" {
		nodeID = strings.ToLower(strings.TrimSpace(req.Hostname))
	}
	if nodeID == "" || nodeID == team.LocalNodeID {
		writeNodeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_node_id", "message": "node_id cannot be empty or node:local"})
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = rec.DisplayName
	}
	secret, err := GenerateRandomHexToken(32)
	if err != nil {
		writeNodeJSON(w, http.StatusInternalServerError, map[string]any{"error": "token_generation_failed"})
		return
	}
	backendsJSON, _ := json.Marshal(req.Backends)
	if len(req.Backends) == 0 {
		backendsJSON = []byte("[]")
	}
	profilesJSON, _ := json.Marshal(req.LocalProfiles)
	if len(req.LocalProfiles) == 0 {
		profilesJSON = []byte("{}")
	}
	backendsDetailJSON, _ := json.Marshal(req.BackendsDetail)
	if len(req.BackendsDetail) == 0 {
		backendsDetailJSON = []byte("[]")
	}
	profilesDetailJSON, _ := json.Marshal(req.LocalProfilesDetail)
	if len(req.LocalProfilesDetail) == 0 {
		profilesDetailJSON = []byte("{}")
	}
	if s.store != nil {
		if _, err := s.store.UpsertNode(r.Context(), team.NodeRecord{
			ID:                      nodeID,
			DisplayName:             displayName,
			OS:                      strings.TrimSpace(req.OS),
			Arch:                    strings.TrimSpace(req.Arch),
			Hostname:                strings.TrimSpace(req.Hostname),
			AgentVersion:            strings.TrimSpace(req.AgentVersion),
			BootID:                  strings.TrimSpace(req.BootID),
			BuildFingerprint:        strings.TrimSpace(req.BuildFingerprint),
			ProtocolVersion:         req.ProtocolVersion,
			DefaultWorkspaceRoot:    strings.TrimSpace(req.DefaultWorkspaceRoot),
			InstallMode:             strings.TrimSpace(req.InstallMode),
			ExecutablePath:          strings.TrimSpace(req.ExecutablePath),
			SecretHash:              HashNodeSecret(secret),
			BackendsJSON:            string(backendsJSON),
			LocalProfilesJSON:       string(profilesJSON),
			BackendsDetailJSON:      string(backendsDetailJSON),
			LocalProfilesDetailJSON: string(profilesDetailJSON),
			Status:                  team.NodeOffline,
		}); err != nil {
			writeNodeJSON(w, http.StatusInternalServerError, map[string]any{"error": "store_error", "message": err.Error()})
			return
		}
	}
	s.Onboarding().MarkPaired(req.PairingToken, nodeID, displayName)
	hubBaseURL := s.BaseURL()
	if pub := strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/"); pub != "" {
		hubBaseURL = pub
	}
	writeNodeJSON(w, http.StatusOK, PairResponse{
		NodeID:     nodeID,
		NodeSecret: secret,
		HubBaseURL: hubBaseURL,
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.Header.Get(HeaderNodeID))
	writeNodeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"node_id": nodeID,
		"online":  s.registry.IsOnline(nodeID),
	})
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.Header.Get(HeaderNodeID))
	if nodeID == "" {
		nodeID = strings.TrimSpace(r.URL.Query().Get("node_id"))
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s.registry.ServeWSConn(r.Context(), nodeID, conn)
}

func (s *Server) handleTeamProxy(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.Header.Get(HeaderNodeID))
	nodeSecret := strings.TrimSpace(r.Header.Get(HeaderNodeSecret))
	if nodeID == "" || nodeSecret == "" || s.store == nil {
		writeNodeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":   "missing_or_invalid_node_credentials",
			"message": "missing X-Node-ID or X-Node-Secret",
		})
		return
	}
	if _, ok, err := s.store.VerifyNodeSecret(r.Context(), nodeID, HashNodeSecret(nodeSecret)); err != nil {
		writeNodeJSON(w, http.StatusInternalServerError, map[string]any{"error": "store_error"})
		return
	} else if !ok {
		writeNodeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":   "missing_or_invalid_node_credentials",
			"message": "invalid node credentials or node disabled",
		})
		return
	}
	if s.teamToolHandler == nil {
		writeNodeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "team_tool_unavailable"})
		return
	}
	s.teamToolHandler.ServeHTTP(w, r)
}

func parseBearerToken(headerVal string) string {
	headerVal = strings.TrimSpace(headerVal)
	if len(headerVal) < 7 || !strings.EqualFold(headerVal[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(headerVal[7:])
}

func writeNodeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
