package team

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"strings"
	"sync"
)

type RunAuth struct {
	Token             string `json:"-"`
	RunID             string `json:"runId"`
	ProjectID         string `json:"projectId"`
	RoleID            string `json:"roleId"`
	TaskID            string `json:"taskId,omitempty"`
	SpecVersion       int    `json:"specVersion"`
	IsTemporaryHelper bool   `json:"isTemporaryHelper"`
	Revoked           bool   `json:"revoked"`
	RevokeReason      string `json:"revokeReason,omitempty"`
}

type TokenRegistry struct {
	mu     sync.RWMutex
	tokens map[string]RunAuth
}

func NewTokenRegistry() *TokenRegistry {
	return &TokenRegistry{
		tokens: map[string]RunAuth{},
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
	r.mu.Lock()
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
	r.mu.Lock()
	defer r.mu.Unlock()
	for tok, auth := range r.tokens {
		if auth.RunID == runID && !auth.Revoked {
			auth.Revoked = true
			auth.RevokeReason = reason
			r.tokens[tok] = auth
		}
	}
}

func (r *TokenRegistry) RevokeByTask(taskID, reason string) {
	if r == nil {
		return
	}
	taskID = strings.TrimSpace(taskID)
	reason = strings.TrimSpace(reason)
	if taskID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for tok, auth := range r.tokens {
		if auth.TaskID == taskID && !auth.Revoked {
			auth.Revoked = true
			auth.RevokeReason = reason
			r.tokens[tok] = auth
		}
	}
}
