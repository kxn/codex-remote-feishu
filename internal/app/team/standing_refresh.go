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
	SessionID    string `json:"sessionId"`
	PromptHash   string `json:"promptHash"`
	CoreHash     string `json:"coreHash,omitempty"`
	HandbookHash string `json:"handbookHash,omitempty"`
	RosterHash   string `json:"rosterHash,omitempty"`
	UpdatedAt    string `json:"updatedAt"`
}

// StandingPromptDigest holds the full standing prompt and partitioned section
// hashes so resumed sessions can emit compact handbook/roster delta updates.
type StandingPromptDigest struct {
	FullPrompt      string
	FullHash        string
	CoreHash        string
	HandbookHash    string
	RosterHash      string
	HandbookSection string
	RosterSection   string
}

func hashStandingText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

func stabilizeRoster(roster []RosterMemberInfo) []RosterMemberInfo {
	stableRoster := make([]RosterMemberInfo, len(roster))
	for i, item := range roster {
		item.ActiveBusy = false
		item.ActiveRunCount = 0
		stableRoster[i] = item
	}
	return stableRoster
}

// BuildStandingPromptDigest builds the stable standing prompt and component
// digests (core instructions vs handbook vs roster) for delta refresh detection.
func BuildStandingPromptDigest(project Project, role Role, roster []RosterMemberInfo, candidates []Role, teamHomeDir, roleHomeDir string) StandingPromptDigest {
	stableRoster := stabilizeRoster(roster)
	fullPrompt := BuildStandingPromptWithRoleKit(project, role, stableRoster, candidates, teamHomeDir, roleHomeDir)
	handbookSec := renderStandingHandbookSection(project, role)
	rosterSec := renderStandingRosterSection(role, stableRoster, candidates)

	coreProj := project
	coreProj.HandbookContent = ""
	corePrompt := BuildStandingPromptWithRoleKit(coreProj, role, nil, nil, teamHomeDir, roleHomeDir)

	return StandingPromptDigest{
		FullPrompt:      fullPrompt,
		FullHash:        hashStandingText(fullPrompt),
		CoreHash:        hashStandingText(corePrompt),
		HandbookHash:    hashStandingText(handbookSec),
		RosterHash:      hashStandingText(rosterSec),
		HandbookSection: handbookSec,
		RosterSection:   rosterSec,
	}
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
	digest := BuildStandingPromptDigest(project, role, roster, candidates, teamHomeDir, roleHomeDir)
	return digest.FullPrompt, digest.FullHash
}

// ComputeStandingRefreshDelta returns only the changed handbook/roster sections
// when core instructions are unchanged, falling back to FullPrompt otherwise.
func ComputeStandingRefreshDelta(teamHomeDir, sessionID string, digest StandingPromptDigest) (string, bool) {
	teamHomeDir = strings.TrimSpace(teamHomeDir)
	sessionID = strings.TrimSpace(sessionID)
	if teamHomeDir == "" || sessionID == "" || strings.TrimSpace(digest.FullHash) == "" {
		return "", false
	}
	path := filepath.Join(teamHomeDir, standingPromptLedgerFile)
	var prev standingPromptRecord
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &prev)
	}
	if prev.PromptHash == "" || (prev.SessionID != "" && prev.SessionID != sessionID) {
		return "", false
	}
	if prev.PromptHash == digest.FullHash {
		return "", false
	}
	if prev.CoreHash != "" && prev.CoreHash == digest.CoreHash {
		var parts []string
		if prev.HandbookHash != digest.HandbookHash && strings.TrimSpace(digest.HandbookSection) != "" {
			parts = append(parts, digest.HandbookSection)
		} else if prev.HandbookHash != digest.HandbookHash {
			parts = append(parts, "## 1.8 本项目共享手册\n- 群公告共享手册已更新。")
		}
		if prev.RosterHash != digest.RosterHash && strings.TrimSpace(digest.RosterSection) != "" {
			parts = append(parts, digest.RosterSection)
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n\n"), true
		}
	}
	return digest.FullPrompt, true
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

// CommitStandingPromptDigest persists the full and partitioned standing-prompt hashes.
func CommitStandingPromptDigest(teamHomeDir, sessionID string, digest StandingPromptDigest, now time.Time) {
	commitStandingRecord(teamHomeDir, standingPromptRecord{
		SessionID:    strings.TrimSpace(sessionID),
		PromptHash:   strings.TrimSpace(digest.FullHash),
		CoreHash:     strings.TrimSpace(digest.CoreHash),
		HandbookHash: strings.TrimSpace(digest.HandbookHash),
		RosterHash:   strings.TrimSpace(digest.RosterHash),
	}, now)
}

// CommitStandingPromptHash atomically persists the session's current standing-prompt hash.
func CommitStandingPromptHash(teamHomeDir, sessionID, currentHash string, now time.Time) {
	commitStandingRecord(teamHomeDir, standingPromptRecord{
		SessionID:  strings.TrimSpace(sessionID),
		PromptHash: strings.TrimSpace(currentHash),
	}, now)
}

func commitStandingRecord(teamHomeDir string, rec standingPromptRecord, now time.Time) {
	teamHomeDir = strings.TrimSpace(teamHomeDir)
	if teamHomeDir == "" || rec.PromptHash == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rec.UpdatedAt = formatTime(now.UTC())
	path := filepath.Join(teamHomeDir, standingPromptLedgerFile)
	if err := os.MkdirAll(teamHomeDir, 0o755); err != nil {
		return
	}
	payload, err := json.Marshal(rec)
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
