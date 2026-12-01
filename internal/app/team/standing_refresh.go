package team

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const standingPromptLedgerFile = ".standing-prompt.json"

type standingPromptRecord struct {
	SessionID  string `json:"sessionId"`
	PromptHash string `json:"promptHash"`
	UpdatedAt  string `json:"updatedAt"`
}

// BuildStableStandingPromptForHash strips volatile roster fields (`ActiveBusy`, `ActiveRunCount`)
// so live busy/idle churn never triggers spurious standing-prompt refreshes.
func BuildStableStandingPromptForHash(project Project, role Role, roster []RosterMemberInfo, teamHomeDir string) (stablePrompt string, hash string) {
	return BuildStableStandingPromptForHashWithCandidates(project, role, roster, nil, teamHomeDir)
}

// BuildStableStandingPromptForHashWithCandidates computes the stable standing
// prompt and hash while preserving uninvited candidate roles for Leaders.
func BuildStableStandingPromptForHashWithCandidates(project Project, role Role, roster []RosterMemberInfo, candidates []Role, teamHomeDir string) (stablePrompt string, hash string) {
	return BuildStableStandingPromptForRoleKit(project, role, roster, candidates, teamHomeDir, "")
}

// BuildStableStandingPromptForRoleKit computes the stable standing prompt and
// hash including the role's private Role Kit directory.
func BuildStableStandingPromptForRoleKit(project Project, role Role, roster []RosterMemberInfo, candidates []Role, teamHomeDir, roleHomeDir string) (stablePrompt string, hash string) {
	stableRoster := make([]RosterMemberInfo, len(roster))
	for i, item := range roster {
		item.ActiveBusy = false
		item.ActiveRunCount = 0
		stableRoster[i] = item
	}
	stablePrompt = BuildStandingPromptWithRoleKit(project, role, stableRoster, candidates, teamHomeDir, roleHomeDir)
	sum := sha256.Sum256([]byte(stablePrompt))
	return stablePrompt, hex.EncodeToString(sum[:16])
}

// ShouldRefreshStandingPrompt returns true ONLY when resuming an existing session
// whose standing-prompt hash changed since that session started or last refreshed.
// Unlike CheckStandingPromptRefresh, it does NOT persist the new hash yet; callers
// should invoke CommitStandingPromptHash once prompt dispatch succeeds.
func ShouldRefreshStandingPrompt(teamHomeDir, sessionID, currentHash string) bool {
	teamHomeDir = strings.TrimSpace(teamHomeDir)
	sessionID = strings.TrimSpace(sessionID)
	currentHash = strings.TrimSpace(currentHash)
	if teamHomeDir == "" || sessionID == "" || currentHash == "" {
		return false
	}
	path := filepath.Join(teamHomeDir, standingPromptLedgerFile)
	var prev standingPromptRecord
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &prev)
	}
	if prev.PromptHash == "" || (prev.SessionID != "" && prev.SessionID != sessionID) {
		return false
	}
	return prev.PromptHash != currentHash
}

// CommitStandingPromptHash atomically persists the session's current standing-prompt hash.
func CommitStandingPromptHash(teamHomeDir, sessionID, currentHash string, now time.Time) {
	teamHomeDir = strings.TrimSpace(teamHomeDir)
	sessionID = strings.TrimSpace(sessionID)
	currentHash = strings.TrimSpace(currentHash)
	if teamHomeDir == "" || currentHash == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	path := filepath.Join(teamHomeDir, standingPromptLedgerFile)
	if err := os.MkdirAll(teamHomeDir, 0o755); err != nil {
		return
	}
	payload, err := json.Marshal(standingPromptRecord{
		SessionID:  sessionID,
		PromptHash: currentHash,
		UpdatedAt:  formatTime(now.UTC()),
	})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(teamHomeDir, ".standing-prompt-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, wErr := tmp.Write(payload); wErr != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if cErr := tmp.Close(); cErr != nil {
		_ = os.Remove(tmpName)
		return
	}
	_ = os.Rename(tmpName, path)
}

// CheckStandingPromptRefresh records the active session's standing-prompt hash
// atomically and returns true ONLY when resuming an existing session whose
// standing-prompt hash changed since that session started or last refreshed.
func CheckStandingPromptRefresh(teamHomeDir, sessionID, currentHash string, now time.Time) bool {
	shouldRefresh := ShouldRefreshStandingPrompt(teamHomeDir, sessionID, currentHash)
	CommitStandingPromptHash(teamHomeDir, sessionID, currentHash, now)
	return shouldRefresh
}
