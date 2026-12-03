package nodehub

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

const DefaultPairingTokenTTL = 15 * time.Minute

type CIDRAllowlist struct {
	nets []*net.IPNet
}

func NewCIDRAllowlist(cidrs []string) (*CIDRAllowlist, error) {
	nets := make([]*net.IPNet, 0, len(cidrs))
	for _, raw := range cidrs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(trimmed)
		if err != nil {
			return nil, fmt.Errorf("parse CIDR %q: %w", raw, err)
		}
		nets = append(nets, ipNet)
	}
	return &CIDRAllowlist{nets: nets}, nil
}

func (a *CIDRAllowlist) AllowRemoteAddr(remoteAddr string) bool {
	if a == nil || len(a.nets) == 0 {
		return false
	}
	host := strings.TrimSpace(remoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	// Strip IPv6 zone if present.
	if idx := strings.IndexByte(host, '%'); idx >= 0 {
		host = host[:idx]
	}
	ip := net.ParseIP(host)
	return a.AllowIP(ip)
}

func (a *CIDRAllowlist) AllowIP(ip net.IP) bool {
	if a == nil || ip == nil {
		return false
	}
	for _, ipNet := range a.nets {
		if ipNet.Contains(ip) {
			return true
		}
	}
	return false
}

func HashNodeSecret(secret string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(secret)))
	return hex.EncodeToString(sum[:])
}

func ConstantTimeSecretMatch(secret, expectedHash string) bool {
	secret = strings.TrimSpace(secret)
	expectedHash = strings.ToLower(strings.TrimSpace(expectedHash))
	if secret == "" || expectedHash == "" {
		return false
	}
	actual := HashNodeSecret(secret)
	return subtle.ConstantTimeCompare([]byte(actual), []byte(expectedHash)) == 1
}

func GenerateRandomHexToken(byteLen int) (string, error) {
	if byteLen <= 0 {
		byteLen = 32
	}
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

type PairingTokenRecord struct {
	Token       string    `json:"token"`
	HintNodeID  string    `json:"hintNodeId,omitempty"`
	DisplayName string    `json:"displayName,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

type PairingManager struct {
	mu     sync.Mutex
	now    func() time.Time
	tokens map[string]PairingTokenRecord
}

func NewPairingManager() *PairingManager {
	return &PairingManager{
		now:    func() time.Time { return time.Now().UTC() },
		tokens: map[string]PairingTokenRecord{},
	}
}

func (m *PairingManager) Issue(ttl time.Duration, hintNodeID, displayName string) (PairingTokenRecord, error) {
	if m == nil {
		return PairingTokenRecord{}, fmt.Errorf("pairing manager is nil")
	}
	if ttl <= 0 {
		ttl = DefaultPairingTokenTTL
	}
	rawToken, err := GenerateRandomHexToken(24)
	if err != nil {
		return PairingTokenRecord{}, err
	}
	now := m.now()
	rec := PairingTokenRecord{
		Token:       "pair_" + rawToken,
		HintNodeID:  strings.TrimSpace(hintNodeID),
		DisplayName: strings.TrimSpace(displayName),
		CreatedAt:   now,
		ExpiresAt:   now.Add(ttl),
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	m.tokens[rec.Token] = rec
	return rec, nil
}

func (m *PairingManager) Consume(token string) (PairingTokenRecord, bool) {
	if m == nil {
		return PairingTokenRecord{}, false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return PairingTokenRecord{}, false
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	for candidate, rec := range m.tokens {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(token)) == 1 {
			delete(m.tokens, candidate)
			return rec, true
		}
	}
	return PairingTokenRecord{}, false
}

func (m *PairingManager) ListActive() []PairingTokenRecord {
	if m == nil {
		return nil
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	out := make([]PairingTokenRecord, 0, len(m.tokens))
	for _, rec := range m.tokens {
		out = append(out, rec)
	}
	return out
}

func (m *PairingManager) pruneLocked(now time.Time) {
	for tok, rec := range m.tokens {
		if !rec.ExpiresAt.After(now) {
			delete(m.tokens, tok)
		}
	}
}
