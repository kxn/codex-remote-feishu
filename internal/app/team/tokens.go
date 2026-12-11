package team

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

const revokedTokenTTL = 10 * time.Minute

type RunAuth struct {
	Token             string    `json:"-"`
	RunID             string    `json:"runId"`
	ProjectID         string    `json:"projectId"`
	RoleID            string    `json:"roleId"`
	TaskID            string    `json:"taskId,omitempty"`
	SpecVersion       int       `json:"specVersion"`
	IsTemporaryHelper bool      `json:"isTemporaryHelper"`
	Revoked           bool      `json:"revoked"`
	RevokeReason      string    `json:"revokeReason,omitempty"`
	RevokedAt         time.Time `json:"-"`
}

type TokenRegistry struct {
	mu     sync.RWMutex
	tokens map[string]RunAuth
	now    func() time.Time
}

func NewTokenRegistry() *TokenRegistry {
	return &TokenRegistry{
		tokens: map[string]RunAuth{},
		now:    func() time.Time { return time.Now().UTC() },
	}
}

func (r *TokenRegistry) Issue(auth RunAuth) string {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		auth.Token = NewID("tok") + NewID("sec")
	} else {
		auth.Token = hex.EncodeToString(raw[:])
	}
	auth.Revoked = false
	auth.RevokeReason = ""
	auth.RevokedAt = time.Time{}
	now := time.Now().UTC()
	if r.now != nil {
		now = r.now().UTC()
	}
	cutoff := now.Add(-revokedTokenTTL)
	r.mu.Lock()
	for tok, existing := range r.tokens {
		if existing.Revoked && !existing.RevokedAt.IsZero() && !existing.RevokedAt.After(cutoff) {
			delete(r.tokens, tok)
		}
	}
	r.tokens[auth.Token] = auth
	r.mu.Unlock()
	return auth.Token
}

func (r *TokenRegistry) Validate(bearer string) (RunAuth, bool) {
	if r == nil {
		return RunAuth{}, false
	}
	bearer = strings.TrimSpace(bearer)
	if bearer == "" {
		return RunAuth{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for tok, auth := range r.tokens {
		if len(tok) == len(bearer) && subtle.ConstantTimeCompare([]byte(tok), []byte(bearer)) == 1 {
			return auth, true
		}
	}
	return RunAuth{}, false
}

func (r *TokenRegistry) RevokeByRun(runID, reason string) {
	if r == nil {
		return
	}
	runID = strings.TrimSpace(runID)
	reason = strings.TrimSpace(reason)
	now := time.Now().UTC()
	if r.now != nil {
		now = r.now().UTC()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for tok, auth := range r.tokens {
		if auth.RunID == runID && !auth.Revoked {
			auth.Revoked = true
			auth.RevokeReason = reason
			auth.RevokedAt = now
			r.tokens[tok] = auth
		}
	}
}

// UpdateSpecVersionByRun advances auth.SpecVersion for active tokens of runID
// when a task spec amendment is delivered live via turn/steer without restart.
func (r *TokenRegistry) UpdateSpecVersionByRun(runID string, specVersion int) {
	if r == nil || specVersion <= 0 {
		return
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for tok, auth := range r.tokens {
		if auth.RunID == runID && !auth.Revoked && auth.SpecVersion < specVersion {
			auth.SpecVersion = specVersion
			r.tokens[tok] = auth
		}
	}
}
