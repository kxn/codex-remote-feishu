package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
)

type roleDMSessionRecord struct {
	ChatID          string    `json:"chatId"`
	NativeSessionID string    `json:"nativeSessionId,omitempty"`
	WorkDir         string    `json:"workDir,omitempty"`
	TurnCount       int       `json:"turnCount,omitempty"`
	UpdatedAt       time.Time `json:"updatedAt,omitempty"`
}

type roleDMTurnResult struct {
	sessionID string
	status    team.RunStatus
	reason    string
}

type dmTurnSink struct {
	mu           sync.Mutex
	onPhase      func(phase string)
	itemOrder    []string
	seenItems    map[string]bool
	streamedBufs map[string]*strings.Builder
	finalTexts   map[string]string
	anonSeq      int
	activeAnonID string
	doneOnce     sync.Once
	doneCh       chan roleDMTurnResult
}

func newDMTurnSink(onPhase func(phase string)) *dmTurnSink {
	return &dmTurnSink{
		onPhase:      onPhase,
		seenItems:    map[string]bool{},
		streamedBufs: map[string]*strings.Builder{},
		finalTexts:   map[string]string{},
		doneCh:       make(chan roleDMTurnResult, 1),
	}
}

func (s *dmTurnSink) ensureItemLocked(itemID string, startAnon bool) string {
	key := strings.TrimSpace(itemID)
	if key == "" {
		if !startAnon && s.activeAnonID != "" {
			key = s.activeAnonID
			s.activeAnonID = ""
		} else {
			if s.activeAnonID == "" {
				s.anonSeq++
				s.activeAnonID = fmt.Sprintf("anon-%d", s.anonSeq)
			}
			key = s.activeAnonID
			if !startAnon {
				s.activeAnonID = ""
			}
		}
	}
	if !s.seenItems[key] {
		s.seenItems[key] = true
		s.itemOrder = append(s.itemOrder, key)
	}
	return key
}

func (s *dmTurnSink) OnPhase(phase string) {
	if s != nil && s.onPhase != nil {
		s.onPhase(phase)
	}
}

func (s *dmTurnSink) OnAssistantDelta(itemID, delta string) {
	if s == nil || delta == "" {
		return
	}
	s.mu.Lock()
	key := s.ensureItemLocked(itemID, true)
	buf := s.streamedBufs[key]
	if buf == nil {
		buf = &strings.Builder{}
		s.streamedBufs[key] = buf
	}
	buf.WriteString(delta)
	s.mu.Unlock()
}

func (s *dmTurnSink) OnAssistantItemCompleted(itemID, text string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	key := s.ensureItemLocked(itemID, false)
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		s.finalTexts[key] = trimmed
	}
	s.mu.Unlock()
}

func (s *dmTurnSink) OnCompleted(_ context.Context, sessionID string, status team.RunStatus, reason string) {
	if s == nil {
		return
	}
	s.doneOnce.Do(func() {
		s.doneCh <- roleDMTurnResult{
			sessionID: strings.TrimSpace(sessionID),
			status:    status,
			reason:    strings.TrimSpace(reason),
		}
	})
}

func (s *dmTurnSink) FinalText() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	parts := make([]string, 0, len(s.itemOrder))
	for _, key := range s.itemOrder {
		part := strings.TrimSpace(s.finalTexts[key])
		if part == "" && s.streamedBufs[key] != nil {
			part = strings.TrimSpace(s.streamedBufs[key].String())
		}
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (c *RoleDMController) sessionsFilePath(roleID string) string {
	roleHome := team.RoleHomeDir(c.resolveStateDir(), roleID)
	if roleHome == "" {
		return ""
	}
	return filepath.Join(roleHome, roleDMSessionsFilename)
}

func (c *RoleDMController) loadSessionRecord(roleID, sessionKey string) roleDMSessionRecord {
	path := c.sessionsFilePath(roleID)
	if path == "" || sessionKey == "" {
		return roleDMSessionRecord{ChatID: sessionKey}
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	records := readDMSessionRecords(path)
	if rec, ok := records[sessionKey]; ok {
		if rec.ChatID == "" {
			rec.ChatID = sessionKey
		}
		return rec
	}
	return roleDMSessionRecord{ChatID: sessionKey}
}

func (c *RoleDMController) updateSessionRecord(roleID, sessionKey string, mutate func(*roleDMSessionRecord)) {
	path := c.sessionsFilePath(roleID)
	if path == "" || sessionKey == "" || mutate == nil {
		return
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	records := readDMSessionRecords(path)
	rec := records[sessionKey]
	if rec.ChatID == "" {
		rec.ChatID = sessionKey
	}
	mutate(&rec)
	rec.UpdatedAt = time.Now().UTC()
	records[sessionKey] = rec
	_ = writeDMSessionRecordsAtomic(path, records)
}

func readDMSessionRecords(path string) map[string]roleDMSessionRecord {
	out := map[string]roleDMSessionRecord{}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return out
	}
	var parsed map[string]roleDMSessionRecord
	if err := json.Unmarshal(raw, &parsed); err == nil && parsed != nil {
		return parsed
	}
	return out
}

func writeDMSessionRecordsAtomic(path string, records map[string]roleDMSessionRecord) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".dm-sessions-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

func splitRoleDMCardChunks(text string, maxRunes int) []string {
	text = strings.TrimSpace(text)
	if text == "" || maxRunes <= 0 {
		return []string{text}
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return []string{text}
	}
	var chunks []string
	for len(runes) > maxRunes {
		cut := maxRunes
		for i := maxRunes; i > maxRunes*3/4; i-- {
			if runes[i-1] == '\n' {
				cut = i
				break
			}
		}
		part := strings.TrimSpace(string(runes[:cut]))
		if part != "" {
			chunks = append(chunks, part)
		}
		runes = []rune(strings.TrimLeft(string(runes[cut:]), "\n"))
	}
	if tail := strings.TrimSpace(string(runes)); tail != "" {
		chunks = append(chunks, tail)
	}
	if len(chunks) == 0 {
		return []string{text}
	}
	return chunks
}

func sanitizeDMToken(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return fallback
	}
	return out
}
