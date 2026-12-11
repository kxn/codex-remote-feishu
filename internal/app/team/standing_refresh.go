package team

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const standingPromptLedgerFile = ".standing-prompt.json"

var standingLedgerMu sync.Mutex

type standingPromptRecord struct {
	SessionID    string `json:"sessionId"`
	PromptHash   string `json:"promptHash"`
	CoreHash     string `json:"coreHash,omitempty"`
	HandbookHash string `json:"handbookHash,omitempty"`
	RosterHash   string `json:"rosterHash,omitempty"`
	UpdatedAt    string `json:"updatedAt"`
}

type standingPromptLedger struct {
	SessionID    string                          `json:"sessionId,omitempty"`
	PromptHash   string                          `json:"promptHash,omitempty"`
	CoreHash     string                          `json:"coreHash,omitempty"`
	HandbookHash string                          `json:"handbookHash,omitempty"`
	RosterHash   string                          `json:"rosterHash,omitempty"`
	UpdatedAt    string                          `json:"updatedAt,omitempty"`
	Sessions     map[string]standingPromptRecord `json:"sessions,omitempty"`
}

// StandingPromptDigest holds the static core prompt, full standing prompt, and
// partitioned section hashes so top-level system prefixes stay static while
// dynamic handbook/roster sections travel in fresh/delta user prompts.
type StandingPromptDigest struct {
	CorePrompt      string
	FullPrompt      string
	FullHash        string
	CoreHash        string
	HandbookHash    string
	RosterHash      string
	HandbookSection string
	RosterSection   string
}

// DynamicSections returns the non-empty dynamic project sections (handbook + roster).
func (d StandingPromptDigest) DynamicSections() string {
	var parts []string
	if hb := strings.TrimSpace(d.HandbookSection); hb != "" {
		parts = append(parts, hb)
	}
	if rs := strings.TrimSpace(d.RosterSection); rs != "" {
		parts = append(parts, rs)
	}
	return strings.Join(parts, "\n\n")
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
		CorePrompt:      corePrompt,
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

func loadStandingRecordForSession(teamHomeDir, sessionID string) (standingPromptRecord, bool) {
	path := filepath.Join(teamHomeDir, standingPromptLedgerFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return standingPromptRecord{}, false
	}
	var ledger standingPromptLedger
	if json.Unmarshal(raw, &ledger) != nil {
		return standingPromptRecord{}, false
	}
	if ledger.Sessions != nil {
		if rec, ok := ledger.Sessions[sessionID]; ok && rec.PromptHash != "" {
			return rec, true
		}
	}
	if ledger.PromptHash != "" && (ledger.SessionID == "" || ledger.SessionID == sessionID) {
		return standingPromptRecord{
			SessionID:    ledger.SessionID,
			PromptHash:   ledger.PromptHash,
			CoreHash:     ledger.CoreHash,
			HandbookHash: ledger.HandbookHash,
			RosterHash:   ledger.RosterHash,
			UpdatedAt:    ledger.UpdatedAt,
		}, true
	}
	return standingPromptRecord{}, false
}

// ComputeStandingRefreshDelta returns only the changed handbook/roster sections
// when core instructions are unchanged, falling back to FullPrompt otherwise.
func ComputeStandingRefreshDelta(teamHomeDir, sessionID string, digest StandingPromptDigest) (string, bool) {
	teamHomeDir = strings.TrimSpace(teamHomeDir)
	sessionID = strings.TrimSpace(sessionID)
	if teamHomeDir == "" || sessionID == "" || strings.TrimSpace(digest.FullHash) == "" {
		return "", false
	}
	standingLedgerMu.Lock()
	prev, ok := loadStandingRecordForSession(teamHomeDir, sessionID)
	standingLedgerMu.Unlock()
	if !ok || prev.PromptHash == "" {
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
	standingLedgerMu.Lock()
	prev, ok := loadStandingRecordForSession(teamHomeDir, sessionID)
	standingLedgerMu.Unlock()
	if !ok || prev.PromptHash == "" {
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
	rec.SessionID = strings.TrimSpace(rec.SessionID)
	if teamHomeDir == "" || rec.PromptHash == "" || rec.SessionID == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rec.UpdatedAt = formatTime(now.UTC())

	standingLedgerMu.Lock()
	defer standingLedgerMu.Unlock()

	path := filepath.Join(teamHomeDir, standingPromptLedgerFile)
	var ledger standingPromptLedger
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &ledger)
	}
	if ledger.Sessions == nil {
		ledger.Sessions = map[string]standingPromptRecord{}
	}
	if ledger.SessionID != "" && ledger.PromptHash != "" {
		if _, exists := ledger.Sessions[ledger.SessionID]; !exists {
			ledger.Sessions[ledger.SessionID] = standingPromptRecord{
				SessionID:    ledger.SessionID,
				PromptHash:   ledger.PromptHash,
				CoreHash:     ledger.CoreHash,
				HandbookHash: ledger.HandbookHash,
				RosterHash:   ledger.RosterHash,
				UpdatedAt:    ledger.UpdatedAt,
			}
		}
	}
	ledger.Sessions[rec.SessionID] = rec
	if len(ledger.Sessions) > 64 {
		type kv struct {
			id string
			ts string
		}
		items := make([]kv, 0, len(ledger.Sessions))
		for k, v := range ledger.Sessions {
			items = append(items, kv{id: k, ts: v.UpdatedAt})
		}
		sort.Slice(items, func(i, j int) bool { return items[i].ts < items[j].ts })
		for _, item := range items[:len(items)-64] {
			delete(ledger.Sessions, item.id)
		}
	}
	// Keep legacy top-level fields synced to the latest record for compatibility.
	ledger.SessionID = rec.SessionID
	ledger.PromptHash = rec.PromptHash
	ledger.CoreHash = rec.CoreHash
	ledger.HandbookHash = rec.HandbookHash
	ledger.RosterHash = rec.RosterHash
	ledger.UpdatedAt = rec.UpdatedAt

	if err := os.MkdirAll(teamHomeDir, 0o755); err != nil {
		return
	}
	payload, err := json.Marshal(ledger)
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
