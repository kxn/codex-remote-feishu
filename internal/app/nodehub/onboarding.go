package nodehub

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	DefaultOnboardingSessionTTL = 15 * time.Minute

	OnboardingStatusWaiting     = "waiting"
	OnboardingStatusPaired      = "paired"
	OnboardingStatusOnlineReady = "online_ready"
	OnboardingStatusExpired     = "expired"
)

type OnboardingSession struct {
	SessionID   string    `json:"sessionId"`
	Token       string    `json:"token"`
	TargetOS    string    `json:"targetOS,omitempty"`
	HintNodeID  string    `json:"hintNodeId,omitempty"`
	DisplayName string    `json:"displayName,omitempty"`
	NodeID      string    `json:"nodeId,omitempty"`
	NodeName    string    `json:"nodeName,omitempty"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"createdAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Error       string    `json:"error,omitempty"`
}

type CreateOnboardingSessionOptions struct {
	TargetOS    string
	HintNodeID  string
	DisplayName string
	TTL         time.Duration
}

// OnboardingManager tracks short-lived edge node onboarding sessions without
// prematurely consuming pairing tokens during bootstrap script or binary fetches.
type OnboardingManager struct {
	mu       sync.Mutex
	now      func() time.Time
	pairing  *PairingManager
	sessions map[string]*OnboardingSession
	byToken  map[string]string
	byNodeID map[string]string
}

func NewOnboardingManager(pairing *PairingManager) *OnboardingManager {
	if pairing == nil {
		pairing = NewPairingManager()
	}
	return &OnboardingManager{
		now:      func() time.Time { return time.Now().UTC() },
		pairing:  pairing,
		sessions: map[string]*OnboardingSession{},
		byToken:  map[string]string{},
		byNodeID: map[string]string{},
	}
}

func (m *OnboardingManager) CreateSession(opts CreateOnboardingSessionOptions) (OnboardingSession, error) {
	if m == nil || m.pairing == nil {
		return OnboardingSession{}, fmt.Errorf("onboarding manager is not initialized")
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultOnboardingSessionTTL
	}
	targetOS := strings.ToLower(strings.TrimSpace(opts.TargetOS))
	if targetOS != "" {
		switch targetOS {
		case "linux", "darwin", "windows":
		default:
			return OnboardingSession{}, fmt.Errorf("unsupported targetOS %q", opts.TargetOS)
		}
	}
	rec, err := m.pairing.Issue(ttl, opts.HintNodeID, opts.DisplayName)
	if err != nil {
		return OnboardingSession{}, err
	}
	rawID, err := GenerateRandomHexToken(12)
	if err != nil {
		return OnboardingSession{}, err
	}
	now := m.now()
	expiresAt := rec.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = now.Add(ttl)
	}
	sess := &OnboardingSession{
		SessionID:   "onb_" + rawID,
		Token:       rec.Token,
		TargetOS:    targetOS,
		HintNodeID:  strings.TrimSpace(opts.HintNodeID),
		DisplayName: strings.TrimSpace(opts.DisplayName),
		Status:      OnboardingStatusWaiting,
		CreatedAt:   now,
		ExpiresAt:   expiresAt,
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	m.sessions[sess.SessionID] = sess
	m.byToken[sess.Token] = sess.SessionID
	return *sess, nil
}

func (m *OnboardingManager) GetSession(sessionID string) (OnboardingSession, bool) {
	if m == nil {
		return OnboardingSession{}, false
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return OnboardingSession{}, false
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	sess, ok := m.sessions[sessionID]
	if !ok || sess == nil {
		return OnboardingSession{}, false
	}
	if sess.Status == OnboardingStatusWaiting && !sess.ExpiresAt.After(now) {
		sess.Status = OnboardingStatusExpired
		if sess.Error == "" {
			sess.Error = "onboarding session expired"
		}
	}
	return *sess, true
}

func (m *OnboardingManager) GetSessionByToken(token string) (OnboardingSession, bool) {
	if m == nil {
		return OnboardingSession{}, false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return OnboardingSession{}, false
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	for candidate, sid := range m.byToken {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(token)) == 1 {
			sess := m.sessions[sid]
			if sess == nil {
				return OnboardingSession{}, false
			}
			if sess.Status == OnboardingStatusWaiting && !sess.ExpiresAt.After(now) {
				sess.Status = OnboardingStatusExpired
				if sess.Error == "" {
					sess.Error = "onboarding session expired"
				}
			}
			return *sess, true
		}
	}
	return OnboardingSession{}, false
}

// ValidateToken verifies a pairing token without consuming it so bootstrap script
// fetch, binary download, and `node pair` can all share the token within its TTL.
func (m *OnboardingManager) ValidateToken(token string) (PairingTokenRecord, bool) {
	if m == nil {
		return PairingTokenRecord{}, false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return PairingTokenRecord{}, false
	}
	now := m.now()
	if m.pairing != nil {
		for _, rec := range m.pairing.ListActive() {
			if subtle.ConstantTimeCompare([]byte(rec.Token), []byte(token)) == 1 && rec.ExpiresAt.After(now) {
				return rec, true
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	for candidate, sid := range m.byToken {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(token)) == 1 {
			sess := m.sessions[sid]
			if sess != nil && sess.Status == OnboardingStatusWaiting && sess.ExpiresAt.After(now) {
				return PairingTokenRecord{
					Token:       sess.Token,
					HintNodeID:  sess.HintNodeID,
					DisplayName: sess.DisplayName,
					CreatedAt:   sess.CreatedAt,
					ExpiresAt:   sess.ExpiresAt,
				}, true
			}
		}
	}
	return PairingTokenRecord{}, false
}

// MarkPaired transitions the matching onboarding session from waiting to paired.
func (m *OnboardingManager) MarkPaired(token, nodeID, nodeName string) (OnboardingSession, bool) {
	if m == nil {
		return OnboardingSession{}, false
	}
	token = strings.TrimSpace(token)
	nodeID = strings.TrimSpace(nodeID)
	nodeName = strings.TrimSpace(nodeName)
	if token == "" || nodeID == "" {
		return OnboardingSession{}, false
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	for candidate, sid := range m.byToken {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(token)) == 1 {
			sess := m.sessions[sid]
			if sess == nil {
				return OnboardingSession{}, false
			}
			if sess.Status != OnboardingStatusOnlineReady {
				sess.Status = OnboardingStatusPaired
			}
			sess.NodeID = nodeID
			if nodeName != "" {
				sess.NodeName = nodeName
			} else if sess.DisplayName != "" && sess.NodeName == "" {
				sess.NodeName = sess.DisplayName
			}
			sess.Error = ""
			m.byNodeID[nodeID] = sid
			return *sess, true
		}
	}
	return OnboardingSession{}, false
}

// MarkOnlineReady transitions a paired onboarding session for nodeID to online_ready.
func (m *OnboardingManager) MarkOnlineReady(nodeID string) (OnboardingSession, bool) {
	if m == nil {
		return OnboardingSession{}, false
	}
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return OnboardingSession{}, false
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	sid := m.byNodeID[nodeID]
	if sid == "" {
		for id, sess := range m.sessions {
			if sess != nil && strings.TrimSpace(sess.NodeID) == nodeID {
				sid = id
				break
			}
		}
	}
	if sid == "" {
		return OnboardingSession{}, false
	}
	sess := m.sessions[sid]
	if sess == nil {
		return OnboardingSession{}, false
	}
	if sess.Status == OnboardingStatusPaired || sess.Status == OnboardingStatusWaiting {
		sess.Status = OnboardingStatusOnlineReady
		sess.Error = ""
	}
	return *sess, true
}

func (m *OnboardingManager) MarkError(sessionID, errMsg string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess, ok := m.sessions[strings.TrimSpace(sessionID)]; ok && sess != nil {
		sess.Error = strings.TrimSpace(errMsg)
	}
}

func (m *OnboardingManager) pruneLocked(now time.Time) {
	const retentionGrace = 15 * time.Minute
	for sid, sess := range m.sessions {
		if sess == nil {
			delete(m.sessions, sid)
			continue
		}
		if sess.Status == OnboardingStatusWaiting && !sess.ExpiresAt.After(now) {
			sess.Status = OnboardingStatusExpired
			if sess.Error == "" {
				sess.Error = "onboarding session expired"
			}
		}
		if !sess.ExpiresAt.IsZero() && now.After(sess.ExpiresAt.Add(retentionGrace)) {
			delete(m.byToken, sess.Token)
			if sess.NodeID != "" && m.byNodeID[sess.NodeID] == sid {
				delete(m.byNodeID, sess.NodeID)
			}
			delete(m.sessions, sid)
		}
	}
}

type serverExtensions struct {
	onboardingOnce sync.Once
	onboarding     *OnboardingManager
	distOnce       sync.Once
	distributor    *BinaryDistributor
	mountRoutes    sync.Once
}

var serverExtMap sync.Map

func (s *Server) ext() *serverExtensions {
	if s == nil {
		return &serverExtensions{}
	}
	if v, ok := serverExtMap.Load(s); ok {
		return v.(*serverExtensions)
	}
	fresh := &serverExtensions{}
	actual, _ := serverExtMap.LoadOrStore(s, fresh)
	return actual.(*serverExtensions)
}

func (s *Server) Onboarding() *OnboardingManager {
	if s == nil {
		return nil
	}
	ext := s.ext()
	ext.onboardingOnce.Do(func() {
		ext.onboarding = NewOnboardingManager(s.pairing)
	})
	return ext.onboarding
}

func (s *Server) BinaryDistributor() *BinaryDistributor {
	if s == nil {
		return nil
	}
	ext := s.ext()
	ext.distOnce.Do(func() {
		ext.distributor = NewBinaryDistributor(BinaryDistributorConfig{})
	})
	return ext.distributor
}

func (s *Server) ConfigureBinaryDistributor(cfg BinaryDistributorConfig) {
	if s == nil {
		return
	}
	s.BinaryDistributor().Configure(cfg)
}

// MountDistributionRoutes registers bootstrap script and binary download endpoints once.
func (s *Server) MountDistributionRoutes() {
	if s == nil || s.mux == nil {
		return
	}
	ext := s.ext()
	ext.mountRoutes.Do(func() {
		s.mux.HandleFunc("GET "+BootstrapShellPath, s.withCIDR(s.HandleBootstrapShell))
		s.mux.HandleFunc("GET "+BootstrapPS1Path, s.withCIDR(s.HandleBootstrapPS1))
		s.mux.HandleFunc("GET "+BinaryDownloadPrefix, s.withCIDR(s.HandleBinaryDownload))
		_ = http.MethodGet
	})
}
