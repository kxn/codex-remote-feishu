package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	acpadapter "github.com/kxn/codex-remote-feishu/internal/adapter/acp"
	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
	"github.com/kxn/codex-remote-feishu/internal/app/opencodeprofile"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/app/wrapper"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	"github.com/kxn/codex-remote-feishu/internal/config"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/state"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

var (
	// ErrSessionNotFound indicates the requested interactive session ID is not active on this node.
	ErrSessionNotFound = errors.New("ERR_SESSION_NOT_FOUND")
	// ErrSessionExists indicates a session with the same instance_id is already running.
	ErrSessionExists = errors.New("ERR_SESSION_EXISTS")
	// ErrInvalidSessionRequest indicates malformed session start/command parameters.
	ErrInvalidSessionRequest = errors.New("INVALID_PAYLOAD")
)

// SessionCallbacks delivers live interactive session output and exit signals
// back to the Node Agent WS transport without holding SessionManager locks.
type SessionCallbacks struct {
	OnHello      func(hello agentproto.Hello)
	OnEvent      func(sessionID string, batch agentproto.EventBatch)
	OnCommandAck func(ack agentproto.CommandAck)
	OnDisconnect func(sessionID, reason string)
}

// NativeSessionStarter launches one wrapper.NativeSession (overridable in tests).
type NativeSessionStarter func(ctx context.Context, cfg wrapper.Config, opts wrapper.NativeSessionOptions) (*wrapper.NativeSession, error)

type managedInteractiveSession struct {
	id               string
	backend          string
	surfaceSessionID string
	threadID         string
	workDir          string
	tempDir          string
	cancel           context.CancelFunc
	session          *wrapper.NativeSession
	pid              int
	startedAt        time.Time
	doneCh           chan struct{}
	doneOnce         sync.Once
	mu               sync.Mutex
	killReason       string
}

func (s *managedInteractiveSession) markDone() {
	if s == nil || s.doneCh == nil {
		return
	}
	s.doneOnce.Do(func() {
		close(s.doneCh)
	})
}

// SessionManager owns active headless interactive single-chat sessions on an Edge Node.
type SessionManager struct {
	cfg         NodeConfig
	runMgr      *RunManager
	starter     NativeSessionStarter
	callbacksMu sync.RWMutex
	callbacks   SessionCallbacks

	mu          sync.Mutex
	pidLedgerMu sync.Mutex
	sessions    map[string]*managedInteractiveSession
	wg          sync.WaitGroup
}

// NewSessionManager creates an interactive SessionManager optionally sharing
// backend upgrade admission state with runMgr.
func NewSessionManager(cfg NodeConfig, runMgr *RunManager, callbacks SessionCallbacks) *SessionManager {
	return &SessionManager{
		cfg:       cfg.Normalized(""),
		runMgr:    runMgr,
		starter:   wrapper.StartNativeSession,
		callbacks: callbacks,
		sessions:  map[string]*managedInteractiveSession{},
	}
}

// SetCallbacks updates the event and disconnect handlers used by active sessions.
func (m *SessionManager) SetCallbacks(callbacks SessionCallbacks) {
	if m == nil {
		return
	}
	m.callbacksMu.Lock()
	m.callbacks = callbacks
	m.callbacksMu.Unlock()
}

// SetStarter overrides how wrapper.NativeSession processes are launched (intended for tests).
func (m *SessionManager) SetStarter(starter NativeSessionStarter) {
	if m == nil {
		return
	}
	if starter == nil {
		starter = wrapper.StartNativeSession
	}
	m.mu.Lock()
	m.starter = starter
	m.mu.Unlock()
}

// ActiveCount returns the number of live interactive sessions on this node.
func (m *SessionManager) ActiveCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

// HasActiveBackendSessions reports whether any interactive session is active for backend.
func (m *SessionManager) HasActiveBackendSessions(backend string) bool {
	if m == nil {
		return false
	}
	norm := strings.ToLower(strings.TrimSpace(backend))
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if s != nil && s.backend == norm {
			return true
		}
	}
	return false
}

// StartSession starts an interactive wrapper.NativeSession for req.
func (m *SessionManager) StartSession(ctx context.Context, req nodehub.SessionStartRequest) (nodehub.SessionStartResponse, error) {
	if m == nil {
		return nodehub.SessionStartResponse{}, fmt.Errorf("session manager is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sessionID := strings.TrimSpace(req.InstanceID)
	if sessionID == "" {
		return nodehub.SessionStartResponse{}, fmt.Errorf("%w: instance_id is required", ErrInvalidSessionRequest)
	}
	backendEnum, ok := agentproto.ParseBackend(agentproto.Backend(req.Backend))
	if !ok {
		return nodehub.SessionStartResponse{}, fmt.Errorf("%w: unsupported backend %q", ErrInvalidSessionRequest, req.Backend)
	}
	backend := string(backendEnum)

	workDir := strings.TrimSpace(req.WorkDir)
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(workDir); ok {
		workDir = strings.TrimSpace(unwrapped)
	}
	if workDir == "" {
		return nodehub.SessionStartResponse{}, fmt.Errorf("%w: work_dir is required", ErrInvalidSessionRequest)
	}
	info, statErr := os.Stat(workDir)
	if statErr != nil || !info.IsDir() {
		return nodehub.SessionStartResponse{}, fmt.Errorf("%w: work_dir %q is not an accessible directory", ErrInvalidSessionRequest, workDir)
	}
	req.WorkDir = workDir
	req.Backend = backend

	if err := validateInteractiveDispatchPolicy(backend, req.ModelSource, req.HubProvider); err != nil {
		return nodehub.SessionStartResponse{}, err
	}

	tempDir, err := os.MkdirTemp("", "cr-node-session-*")
	if err != nil {
		return nodehub.SessionStartResponse{}, fmt.Errorf("create temp session dir: %w", err)
	}
	cleanupTemp := true
	defer func() {
		if cleanupTemp {
			_ = os.RemoveAll(tempDir)
		}
	}()

	nativeCfg, err := buildInteractiveWrapperConfig(tempDir, m.cfg, req)
	if err != nil {
		return nodehub.SessionStartResponse{}, err
	}

	surfaceSessionID := strings.TrimSpace(req.SurfaceSessionID)
	threadID := strings.TrimSpace(req.ThreadID)
	allowThreadEvict := backend != string(agentproto.BackendCodexLive)

	if surfaceSessionID != "" || (allowThreadEvict && threadID != "") {
		m.mu.Lock()
		var conflicts []*managedInteractiveSession
		for id, s := range m.sessions {
			if s == nil || id == sessionID {
				continue
			}
			sameSurface := surfaceSessionID != "" && s.surfaceSessionID == surfaceSessionID
			sameThread := allowThreadEvict && threadID != "" && s.threadID == threadID && s.backend == backend
			if sameSurface || sameThread {
				s.mu.Lock()
				if s.killReason == "" {
					s.killReason = "superseded_by_new_session"
				}
				s.mu.Unlock()
				conflicts = append(conflicts, s)
				delete(m.sessions, id)
			}
		}
		m.mu.Unlock()

		for _, prev := range conflicts {
			prev.mu.Lock()
			prevNative := prev.session
			prevCancel := prev.cancel
			prev.mu.Unlock()
			if prevCancel != nil {
				prevCancel()
			}
			if prevNative != nil {
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = prevNative.Close(closeCtx)
				closeCancel()
			}
			if prev.doneCh != nil {
				waitCtx, waitCancel := context.WithTimeout(ctx, 5*time.Second)
				select {
				case <-prev.doneCh:
				case <-waitCtx.Done():
				}
				waitCancel()
			}
		}
	}

	sessionCtx, sessionCancel := context.WithCancel(context.Background())
	entry := &managedInteractiveSession{
		id:               sessionID,
		backend:          backend,
		surfaceSessionID: surfaceSessionID,
		threadID:         threadID,
		workDir:          workDir,
		tempDir:          tempDir,
		startedAt:        time.Now().UTC(),
		cancel:           sessionCancel,
		doneCh:           make(chan struct{}),
	}

	m.mu.Lock()
	if m.sessions == nil {
		m.sessions = map[string]*managedInteractiveSession{}
	}
	if _, exists := m.sessions[sessionID]; exists {
		m.mu.Unlock()
		sessionCancel()
		entry.markDone()
		return nodehub.SessionStartResponse{}, fmt.Errorf("%w: session %s is already active", ErrSessionExists, sessionID)
	}
	starter := m.starter
	if starter == nil {
		starter = wrapper.StartNativeSession
	}
	m.sessions[sessionID] = entry
	m.wg.Add(1)
	m.mu.Unlock()

	sink := &interactiveSessionSink{
		mgr:       m,
		sessionID: sessionID,
	}
	native, startErr := starter(sessionCtx, nativeCfg, wrapper.NativeSessionOptions{
		Events: sink,
		OnProcess: func(pid int) {
			observeNodeProcess(ctx, pid)
			m.recordSessionPID(entry, pid)
		},
	})
	if startErr != nil {
		sessionCancel()
		m.removeSessionIfSame(sessionID, entry)
		m.removeSessionPID(sessionID)
		entry.markDone()
		m.wg.Done()
		return nodehub.SessionStartResponse{}, startErr
	}

	m.mu.Lock()
	// Re-check slot ownership in case CloseAll removed or replaced us during start.
	cur := m.sessions[sessionID]
	if cur != entry {
		m.mu.Unlock()
		sessionCancel()
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = native.Close(closeCtx)
		closeCancel()
		m.removeSessionPID(sessionID)
		_ = os.RemoveAll(tempDir)
		cleanupTemp = false
		entry.markDone()
		m.wg.Done()
		return nodehub.SessionStartResponse{}, fmt.Errorf("%w: session %s closed during startup", ErrSessionNotFound, sessionID)
	}
	entry.mu.Lock()
	entry.session = native
	entry.mu.Unlock()
	cleanupTemp = false
	m.mu.Unlock()

	go m.watchSessionExit(entry, native)

	m.callbacksMu.RLock()
	onHello := m.callbacks.OnHello
	m.callbacksMu.RUnlock()
	if onHello != nil {
		hello := native.Hello()
		if hello.Protocol == "" {
			hello.Protocol = agentproto.WireProtocol
		}
		if hello.Instance.InstanceID == "" {
			hello.Instance.InstanceID = sessionID
		}
		if hello.Instance.NodeID == "" {
			hello.Instance.NodeID = m.cfg.NodeID
		}
		if hello.Instance.NodeDisplayName == "" {
			hello.Instance.NodeDisplayName = m.cfg.DisplayName
		}
		hello.Instance.Backend = backendEnum
		hello.Instance.WorkspaceRoot = workDir
		hello.Instance.WorkspaceKey = workDir
		if hello.Instance.Source == "" {
			hello.Instance.Source = string(state.InstanceSourceHeadless)
		}
		hello.Instance.PID = 0
		hello.Instance.Managed = true
		hello.CapabilitiesDeclared = true
		onHello(hello)
	}

	return nodehub.SessionStartResponse{
		Accepted:   true,
		InstanceID: sessionID,
		WorkDir:    workDir,
	}, nil
}

// SendSessionCommand forwards an agentproto.Command to an active interactive session.
func (m *SessionManager) SendSessionCommand(ctx context.Context, req nodehub.SessionCommandEnvelope) error {
	if m == nil {
		return fmt.Errorf("%w: session manager unavailable", ErrSessionNotFound)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sessionID := strings.TrimSpace(req.InstanceID)
	if sessionID == "" {
		return fmt.Errorf("%w: instance_id is required", ErrInvalidSessionRequest)
	}

	m.mu.Lock()
	entry := m.sessions[sessionID]
	var native *wrapper.NativeSession
	if entry != nil {
		native = entry.session
	}
	m.mu.Unlock()

	if native == nil {
		return fmt.Errorf("%w: session %s is not active", ErrSessionNotFound, sessionID)
	}
	if _, unwrapped, ok := state.ParseRemoteWorkspaceKey(req.Command.Target.CWD); ok {
		req.Command.Target.CWD = unwrapped
	}
	err := native.Send(ctx, req.Command)
	if req.Command.CommandID != "" {
		m.callbacksMu.RLock()
		onAck := m.callbacks.OnCommandAck
		m.callbacksMu.RUnlock()
		if onAck != nil {
			ack := agentproto.CommandAck{
				CommandID:  req.Command.CommandID,
				InstanceID: sessionID,
				Accepted:   err == nil,
			}
			if err != nil {
				ack.Error = err.Error()
			}
			onAck(ack)
		}
	}
	return err
}

// KillSession stops an active interactive session and triggers temp cleanup.
func (m *SessionManager) KillSession(ctx context.Context, req nodehub.SessionKillRequest) error {
	if m == nil {
		return fmt.Errorf("%w: session manager unavailable", ErrSessionNotFound)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sessionID := strings.TrimSpace(req.InstanceID)
	if sessionID == "" {
		return fmt.Errorf("%w: instance_id is required", ErrInvalidSessionRequest)
	}

	m.mu.Lock()
	entry := m.sessions[sessionID]
	var native *wrapper.NativeSession
	if entry != nil {
		native = entry.session
	}
	m.mu.Unlock()

	if entry == nil || native == nil {
		return fmt.Errorf("%w: session %s is not active", ErrSessionNotFound, sessionID)
	}

	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "killed"
	}
	entry.mu.Lock()
	entry.killReason = reason
	entry.mu.Unlock()

	err := native.Close(ctx)
	if entry.cancel != nil {
		entry.cancel()
	}
	return err
}

// CloseAll terminates all active interactive sessions and waits for cleanup completion.
func (m *SessionManager) CloseAll() {
	m.CloseAllWithReason("agent_shutdown")
}

// CloseAllWithReason terminates all active interactive sessions with the given
// disconnect reason and waits up to 5s per session for cleanup completion.
func (m *SessionManager) CloseAllWithReason(reason string) {
	if m == nil {
		return
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "agent_shutdown"
	}
	m.mu.Lock()
	entries := make([]*managedInteractiveSession, 0, len(m.sessions))
	for id, entry := range m.sessions {
		if entry != nil {
			entries = append(entries, entry)
		}
		delete(m.sessions, id)
	}
	m.mu.Unlock()

	var closeWG sync.WaitGroup
	for _, entry := range entries {
		entry := entry
		closeWG.Add(1)
		go func() {
			defer closeWG.Done()
			entry.mu.Lock()
			if entry.killReason == "" {
				entry.killReason = reason
			}
			native := entry.session
			cancel := entry.cancel
			entry.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			if native != nil {
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = native.Close(closeCtx)
				closeCancel()
			}
		}()
	}
	closeWG.Wait()
	m.wg.Wait()
}

func (m *SessionManager) watchSessionExit(entry *managedInteractiveSession, native *wrapper.NativeSession) {
	defer func() {
		entry.markDone()
		m.wg.Done()
	}()
	<-native.Done()
	exitErr := native.Err()

	if entry.cancel != nil {
		entry.cancel()
	}
	m.removeSessionIfSame(entry.id, entry)
	m.removeSessionPID(entry.id)
	_ = os.RemoveAll(entry.tempDir)

	entry.mu.Lock()
	reason := entry.killReason
	entry.mu.Unlock()
	if reason == "" {
		if exitErr != nil {
			reason = exitErr.Error()
		} else {
			reason = "exited"
		}
	}

	m.callbacksMu.RLock()
	onDisconnect := m.callbacks.OnDisconnect
	m.callbacksMu.RUnlock()
	if onDisconnect != nil {
		onDisconnect(entry.id, reason)
	}
}

func (m *SessionManager) removeSessionIfSame(sessionID string, expected *managedInteractiveSession) {
	m.mu.Lock()
	if cur, ok := m.sessions[sessionID]; ok && cur == expected {
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()
}

type interactiveSessionSink struct {
	mgr       *SessionManager
	sessionID string
}

func (s *interactiveSessionSink) SendEvents(events []agentproto.Event) error {
	if s == nil || s.mgr == nil || len(events) == 0 {
		return nil
	}
	s.mgr.callbacksMu.RLock()
	onEvent := s.mgr.callbacks.OnEvent
	s.mgr.callbacksMu.RUnlock()
	if onEvent != nil {
		onEvent(s.sessionID, agentproto.EventBatch{
			InstanceID: s.sessionID,
			Events:     events,
		})
	}
	return nil
}

// HandleStartSessionRPC decodes and executes MethodSessionStartHeadless.
func (m *SessionManager) HandleStartSessionRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.SessionStartRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	res, err := m.StartSession(ctx, req)
	if err != nil {
		return nil, mapSessionRPCError("SESSION_START_FAILED", err)
	}
	return res, nil
}

// HandleKillSessionRPC decodes and executes MethodSessionKillHeadless.
func (m *SessionManager) HandleKillSessionRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.SessionKillRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	if err := m.KillSession(ctx, req); err != nil {
		return nil, mapSessionRPCError("SESSION_KILL_FAILED", err)
	}
	return map[string]any{"status": "ok", "instance_id": req.InstanceID}, nil
}

// HandleSessionCommandRPC decodes and executes MethodSessionCommand.
func (m *SessionManager) HandleSessionCommandRPC(ctx context.Context, payload json.RawMessage) (any, *nodehub.RPCError) {
	var req nodehub.SessionCommandEnvelope
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	}
	if err := m.SendSessionCommand(ctx, req); err != nil {
		return nil, mapSessionRPCError("SESSION_COMMAND_FAILED", err)
	}
	return map[string]any{"status": "ok", "instance_id": req.InstanceID}, nil
}

func mapSessionRPCError(fallbackCode string, err error) *nodehub.RPCError {
	switch {
	case errors.Is(err, ErrInvalidSessionRequest):
		return &nodehub.RPCError{Code: "INVALID_PAYLOAD", Message: err.Error()}
	case errors.Is(err, ErrOAuthDispatchForbidden) || strings.Contains(err.Error(), ErrOAuthDispatchForbidden.Error()):
		return &nodehub.RPCError{Code: ErrOAuthDispatchForbidden.Error(), Message: err.Error()}
	case errors.Is(err, ErrSessionNotFound):
		return &nodehub.RPCError{Code: ErrSessionNotFound.Error(), Message: err.Error()}
	case errors.Is(err, ErrSessionExists):
		return &nodehub.RPCError{Code: ErrSessionExists.Error(), Message: err.Error()}
	default:
		return &nodehub.RPCError{Code: fallbackCode, Message: err.Error()}
	}
}

func validateInteractiveDispatchPolicy(backend, modelSource string, provider *team.DispatchedModel) error {
	return validateModelDispatchPolicy(backend, modelSource, provider)
}

func buildInteractiveWrapperConfig(tempDir string, nodeCfg NodeConfig, req nodehub.SessionStartRequest) (wrapper.Config, error) {
	loaded, err := config.LoadAppConfig()
	if err != nil {
		return wrapper.Config{}, fmt.Errorf("load node backend config: %w", err)
	}

	backend := strings.ToLower(strings.TrimSpace(req.Backend))
	isHubDispatch := team.NormalizeModelSource(req.ModelSource) == team.ModelSourceHubDispatch
	localProfile := strings.TrimSpace(req.LocalProfileName)

	baseEnv := os.Environ()
	cfg := wrapper.Config{
		Backend:                  agentproto.Backend(backend),
		InstanceID:               strings.TrimSpace(req.InstanceID),
		WorkspaceRoot:            req.WorkDir,
		ConfigPath:               loaded.Path,
		ChildEnv:                 append([]string(nil), baseEnv...),
		ResumeThreadID:           strings.TrimSpace(req.ThreadID),
		Source:                   string(state.InstanceSourceHeadless),
		RuntimePaths:             relayruntime.Paths{StateDir: tempDir},
		DisableMCPPublish:        true,
		DisablePromptSuggestions: true,
	}

	switch backend {
	case "codex-live":
		cfg.CodexRealBinary = loaded.Config.Wrapper.CodexRealBinary
		cfg.Args = []string{"codex-live"}

	case "codex":
		cfg.CodexRealBinary = loaded.Config.Wrapper.CodexRealBinary
		cfg.CodexTargetPolicyFromConfig = true
		cfg.CodexProfileID = localProfile
		var args []string
		if isHubDispatch && req.HubProvider != nil {
			// Ephemeral hub_dispatch config: pass API key only in process env + CLI -c flags.
			codexHome := filepath.Join(tempDir, "codex-home")
			if err := os.MkdirAll(codexHome, 0o700); err != nil {
				return wrapper.Config{}, err
			}
			cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "CODEX_HOME", codexHome)
			cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "CODEX_REMOTE_HUB_API_KEY", strings.TrimSpace(req.HubProvider.APIKey))
			modelName := strings.TrimSpace(req.HubProvider.Model)
			if strings.TrimSpace(req.Model) != "" {
				modelName = strings.TrimSpace(req.Model)
			}
			for _, override := range []string{
				`model_provider="hub_dispatch"`,
				fmt.Sprintf("model=%q", modelName),
				`cli_auth_credentials_store="ephemeral"`,
				fmt.Sprintf("model_providers.hub_dispatch.name=%q", strings.TrimSpace(req.HubProvider.ProviderID)),
				fmt.Sprintf("model_providers.hub_dispatch.base_url=%q", strings.TrimSpace(req.HubProvider.BaseURL)),
				`model_providers.hub_dispatch.wire_api="responses"`,
				`model_providers.hub_dispatch.env_key="CODEX_REMOTE_HUB_API_KEY"`,
				`model_providers.hub_dispatch.requires_openai_auth=false`,
				`model_providers.hub_dispatch.supports_websockets=false`,
			} {
				args = append(args, "-c", override)
			}
		} else if localProfile != "" && localProfile != "default" {
			args = append(args, "--profile", localProfile)
		}
		args = append(args, "app-server")
		cfg.Args = args

	case "claude":
		cfg.Args = []string{"claude-app-server"}
		cfg.ClaudeReasoningEffort = strings.TrimSpace(req.ReasoningEffort)
		profile := config.BuiltInClaudeProfile()
		if isHubDispatch && req.HubProvider != nil {
			claudeDir := filepath.Join(tempDir, "claude-home")
			if err := os.MkdirAll(claudeDir, 0o700); err != nil {
				return wrapper.Config{}, err
			}
			stateFile := filepath.Join(claudeDir, ".claude.json")
			if err := atomicfile.Write(stateFile, []byte("{\"hasCompletedOnboarding\":true}\n"), 0o600); err != nil {
				return wrapper.Config{}, err
			}
			modelName := strings.TrimSpace(req.HubProvider.Model)
			if strings.TrimSpace(req.Model) != "" {
				modelName = strings.TrimSpace(req.Model)
			}
			profile = config.ClaudeProfile{
				ClaudeProfileConfig: config.ClaudeProfileConfig{
					ID:        "node-hub",
					AuthMode:  config.ClaudeAuthModeAuthToken,
					BaseURL:   strings.TrimSpace(req.HubProvider.BaseURL),
					AuthToken: strings.TrimSpace(req.HubProvider.APIKey),
					Model:     modelName,
				},
			}
			cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "CLAUDE_CONFIG_DIR", claudeDir)
		} else if localProfile != "" && localProfile != "default" {
			profileID := resolveNamedClaudeProfileID(loaded.Config, localProfile)
			resolved, status, ok := config.ResolveClaudeProfileWithStatus(loaded.Config, profileID)
			if !ok || status != "" {
				return wrapper.Config{}, fmt.Errorf("node Claude profile %q unavailable: %s", localProfile, status)
			}
			profile = resolved
			cfg.ClaudeProfileID = resolved.ID
		}
		env, err := config.ApplyClaudeProfileLaunchEnv(cfg.ChildEnv, profile)
		if err != nil {
			return wrapper.Config{}, err
		}
		cfg.ChildEnv = env

	case "opencode":
		profile := config.BuiltInOpenCodeProfile()
		if isHubDispatch && req.HubProvider != nil {
			modelName := strings.TrimSpace(req.HubProvider.Model)
			if strings.TrimSpace(req.Model) != "" {
				modelName = strings.TrimSpace(req.Model)
			}
			provType := config.OpenCodeProviderTypeOpenAICompatibleChat
			if config.NormalizeModelProviderProtocol(req.HubProvider.Protocol) == config.ModelProviderProtocolGoogleGemini {
				provType = config.OpenCodeProviderTypeGoogleGemini
			}
			profile = config.OpenCodeProfile{
				OpenCodeAPIProfileSecretConfig: config.OpenCodeAPIProfileSecretConfig{
					ID:                "node-hub",
					Name:              strings.TrimSpace(req.HubProvider.ProviderID),
					Revision:          1,
					SourceKind:        config.OpenCodeSourceKindProvider,
					ProviderType:      provType,
					BaseURL:           strings.TrimSpace(req.HubProvider.BaseURL),
					APIKey:            strings.TrimSpace(req.HubProvider.APIKey),
					Model:             modelName,
					ProjectConfigMode: config.OpenCodeProjectConfigDisable,
				},
			}
			openCodeDBDir := filepath.Join(tempDir, "opencode")
			if err := os.MkdirAll(openCodeDBDir, 0o700); err != nil {
				return wrapper.Config{}, err
			}
			cfg.ChildEnv = config.UpsertEnvValue(cfg.ChildEnv, "OPENCODE_DB", filepath.Join(openCodeDBDir, "opencode.db"))
		} else if localProfile != "" && localProfile != "default" {
			profileID := nodeLocalProfileID(loaded.Config, "opencode", localProfile)
			resolved, status, ok := config.ResolveOpenCodeProfileWithStatus(loaded.Config, profileID)
			if !ok || status != "" {
				return wrapper.Config{}, fmt.Errorf("node OpenCode profile %q unavailable: %s", localProfile, status)
			}
			profile = resolved
			cfg.OpenCodeProfileID = resolved.ID
		}
		accessMode := strings.TrimSpace(req.AccessMode)
		if accessMode == "" {
			accessMode = os.Getenv(config.OpenCodeRuntimeAccessModeEnv)
		}
		accessMode = state.NormalizeOpenCodeRuntimeAccessMode(accessMode)
		material, err := opencodeprofile.CompileLaunchMaterial(opencodeprofile.CompileInput{
			Profile:           profile,
			WorkspaceRoot:     req.WorkDir,
			RuntimeDir:        tempDir,
			BaseEnv:           cfg.ChildEnv,
			RuntimeAccessMode: accessMode,
		})
		if err != nil {
			return wrapper.Config{}, err
		}
		cfg.Args = append([]string{"opencode-acp"}, material.Args...)
		cfg.ChildEnv = material.Env
		cfg.OpenCodeRuntimeAccessMode = accessMode
		if strings.TrimSpace(req.ReasoningEffort) != "" {
			cfg.OpenCodeEffort = strings.TrimSpace(req.ReasoningEffort)
		} else {
			cfg.OpenCodeEffort = profile.ReasoningEffort
		}

	case "deepseek":
		cfg.Args = append([]string{"deepseek-acp"}, acpadapter.DeepSeekBaseACPArgs()...)
		accessMode := strings.TrimSpace(req.AccessMode)
		if accessMode == "" {
			accessMode = os.Getenv(config.DeepSeekRuntimeAccessModeEnv)
		}
		accessMode = state.NormalizeDeepSeekRuntimeAccessMode(accessMode)
		cfg.DeepSeekRuntimeAccessMode = accessMode
		cfg.DeepSeekModel = strings.TrimSpace(req.Model)
		cfg.DeepSeekEffort = strings.TrimSpace(req.ReasoningEffort)
		if isHubDispatch && req.HubProvider != nil {
			dsTempHome := filepath.Join(tempDir, "deepseek")
			if err := os.MkdirAll(dsTempHome, 0o700); err != nil {
				return wrapper.Config{}, err
			}
			providerType := config.DeepSeekProviderOpenAICompatible
			switch config.NormalizeModelProviderProtocol(req.HubProvider.Protocol) {
			case config.ModelProviderProtocolAnthropicMessages:
				providerType = config.DeepSeekProviderAnthropicCompatible
			case config.ModelProviderProtocolLegacyDeepSeekOfficial:
				providerType = config.DeepSeekProviderDeepSeekOfficial
			}
			modelName := strings.TrimSpace(req.HubProvider.Model)
			if cfg.DeepSeekModel != "" {
				modelName = cfg.DeepSeekModel
			}
			profCfg := config.DeepSeekProfileConfig{
				ID:           "node-hub",
				Name:         strings.TrimSpace(req.HubProvider.ProviderID),
				SourceKind:   config.DeepSeekSourceKindProvider,
				ProviderType: providerType,
				BaseURL:      strings.TrimSpace(req.HubProvider.BaseURL),
				APIKey:       strings.TrimSpace(req.HubProvider.APIKey),
				Model:        modelName,
			}
			teamMode := false
			spec := wrapper.DeepSeekLaunchSpec{
				Profile:        &profCfg,
				TeamMode:       &teamMode,
				DenyEscalation: false,
			}
			encoded, err := json.Marshal(spec)
			if err != nil {
				return wrapper.Config{}, err
			}
			cfg.DeepSeekHomeDir = dsTempHome
			cfg.DeepSeekLaunchJSON = string(encoded)
			if cfg.DeepSeekModel == "" {
				cfg.DeepSeekModel = modelName
			}
		} else if localProfile != "" && localProfile != "default" {
			profileID := nodeLocalProfileID(loaded.Config, "deepseek", localProfile)
			resolved, status, ok := config.ResolveDeepSeekProfileWithStatus(loaded.Config, profileID)
			if !ok || status != "" {
				return wrapper.Config{}, fmt.Errorf("node DeepSeek profile %q unavailable: %s", localProfile, status)
			}
			cfg.DeepSeekProfileID = resolved.ID
		}

	case "antigravity":
		cfg.Args = append([]string{"antigravity-acp"}, acpadapter.AntigravityBaseACPArgs()...)
		accessMode := strings.TrimSpace(req.AccessMode)
		if accessMode == "" {
			accessMode = os.Getenv(config.AntigravityRuntimeAccessModeEnv)
		}
		accessMode = state.NormalizeAntigravityRuntimeAccessMode(accessMode)
		cfg.AntigravityRuntimeAccessMode = accessMode
		cfg.AntigravityModel = strings.TrimSpace(req.Model)
		cfg.AntigravityEffort = strings.TrimSpace(req.ReasoningEffort)
		if localProfile != "" && localProfile != "default" {
			profileID := nodeLocalProfileID(loaded.Config, "antigravity", localProfile)
			profile, ok := config.ResolveAntigravityProfile(loaded.Config, profileID)
			if !ok {
				return wrapper.Config{}, fmt.Errorf("node Antigravity profile %q unavailable", localProfile)
			}
			cfg.AntigravityProfileID = profile.ID
			if cfg.AntigravityModel == "" {
				cfg.AntigravityModel = profile.Model
			}
			if cfg.AntigravityEffort == "" {
				cfg.AntigravityEffort = profile.ReasoningEffort
			}
		}
	}

	_ = nodeCfg
	return cfg, nil
}

func resolveNamedClaudeProfileID(cfg config.AppConfig, name string) string {
	for _, p := range config.ListClaudeProfiles(cfg) {
		if p.Name == name {
			return p.ID
		}
	}
	return name
}
