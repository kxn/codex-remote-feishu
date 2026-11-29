package team

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	MaxMemoryIndexLines = 200
	MaxMemoryIndexBytes = 16 * 1024
)

// RoleHomeDir computes the persistent per-role directory under `<stateDir>/team-homes/<role>`
// without creating directories or files on disk.
func RoleHomeDir(stateDir, roleID string) string {
	base := strings.TrimSpace(stateDir)
	if base == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(base), "team-homes", sanitizePathToken(roleID, "role"))
}

// EnsureRoleHome prepares a persistent per-role TEAM_HOME directory containing
// `MEMORY.md` and a `notes/` subdirectory under `<stateDir>/team-homes/<role>`.
func EnsureRoleHome(stateDir, roleID string) (string, error) {
	base := strings.TrimSpace(stateDir)
	if base == "" {
		base = os.TempDir()
	}
	homeDir := RoleHomeDir(base, roleID)
	notesDir := filepath.Join(homeDir, "notes")
	if err := os.MkdirAll(notesDir, 0o755); err != nil {
		return "", fmt.Errorf("create team home: %w", err)
	}
	memPath := filepath.Join(homeDir, "MEMORY.md")
	if _, err := os.Stat(memPath); os.IsNotExist(err) {
		initial := "# MEMORY.md（持久记忆索引，保持 ≤ 200 行）\n\n<!-- 将重要约定、踩坑结论与长期上下文索引记录于此；细节拆入 notes/<topic>.md -->\n"
		if wErr := os.WriteFile(memPath, []byte(initial), 0o644); wErr != nil {
			return "", fmt.Errorf("init MEMORY.md: %w", wErr)
		}
	}
	return homeDir, nil
}

// WriteRoleTokenFile updates the dynamic run bearer token file inside TEAM_HOME
// so warm-reused carrier subprocesses always resolve the current active run's token.
func WriteRoleTokenFile(homeDir, token string) string {
	homeDir = strings.TrimSpace(homeDir)
	if homeDir == "" {
		return ""
	}
	path := filepath.Join(homeDir, ".teamctl-token")
	if err := os.WriteFile(path, []byte(strings.TrimSpace(token)+"\n"), 0o600); err != nil {
		return ""
	}
	return path
}

// ClearRoleTokenFile clears any active run token inside TEAM_HOME when a turn finishes.
func ClearRoleTokenFile(homeDir string) {
	homeDir = strings.TrimSpace(homeDir)
	if homeDir == "" {
		return
	}
	_ = os.Remove(filepath.Join(homeDir, ".teamctl-token"))
}

// WriteTaskTokenFile writes an isolated per-task bearer token file inside TEAM_HOME
// so concurrent runs owned by the same role do not overwrite each other's credentials.
func WriteTaskTokenFile(homeDir, taskID, token string) string {
	homeDir = strings.TrimSpace(homeDir)
	taskID = strings.TrimSpace(taskID)
	if homeDir == "" || taskID == "" {
		return WriteRoleTokenFile(homeDir, token)
	}
	dir := filepath.Join(homeDir, "tokens")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	path := filepath.Join(dir, sanitizePathToken(taskID, "task")+".token")
	if err := os.WriteFile(path, []byte(strings.TrimSpace(token)+"\n"), 0o600); err != nil {
		return ""
	}
	return path
}

// ClearTokenFile removes a specific run token file if present.
func ClearTokenFile(path string) {
	path = strings.TrimSpace(path)
	if path == "" {
		return
	}
	_ = os.Remove(path)
}

// ReadStartupMemoryIndex loads `MEMORY.md` (and lists `notes/*.md` filenames)
// capped to 200 lines / 16KB for fresh or recycled sessions ONLY (preserving Prompt Cache on resume).
func ReadStartupMemoryIndex(homeDir string) string {
	homeDir = strings.TrimSpace(homeDir)
	if homeDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(homeDir, "MEMORY.md"))
	if err != nil {
		return ""
	}
	notes, _ := ListRoleNoteFiles(homeDir)
	rawStr := string(raw)
	totalLines, totalBytes, _ := measureMemoryStats(rawStr)
	body, truncated := clampMemoryContent(rawStr, MaxMemoryIndexLines, MaxMemoryIndexBytes)
	if strings.TrimSpace(body) == "" && len(notes) == 0 {
		return ""
	}
	shownLines, shownBytes, _ := measureMemoryStats(body)
	var b strings.Builder
	fmt.Fprintf(&b, "<memory-index home=%q>\n", homeDir)
	if body != "" {
		b.WriteString(body)
		b.WriteByte('\n')
	}
	if truncated {
		fmt.Fprintf(&b, "[memory-index truncated: total_lines=%d total_bytes=%d shown_lines=%d shown_bytes=%d]\n",
			totalLines, totalBytes, shownLines, shownBytes)
	}
	if len(notes) > 0 {
		b.WriteString("可用专题笔记 (notes/): ")
		b.WriteString(strings.Join(notes, ", "))
		b.WriteByte('\n')
	}
	b.WriteString("</memory-index>")
	return b.String()
}

// ListRoleNoteFiles lists markdown filenames under `<homeDir>/notes/`.
func ListRoleNoteFiles(homeDir string) ([]string, error) {
	notesDir := filepath.Join(strings.TrimSpace(homeDir), "notes")
	entries, err := os.ReadDir(notesDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names, nil
}

func InspectMemoryFile(homeDir string) (lines int, bytesLen int, exists bool) {
	homeDir = strings.TrimSpace(homeDir)
	if homeDir == "" {
		return 0, 0, false
	}
	raw, err := os.ReadFile(filepath.Join(homeDir, "MEMORY.md"))
	if err != nil {
		return 0, 0, false
	}
	lines, bytesLen, _ = measureMemoryStats(string(raw))
	return lines, bytesLen, true
}

func measureMemoryStats(raw string) (lines int, bytesLen int, nonEmpty bool) {
	bytesLen = len(raw)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, bytesLen, false
	}
	return strings.Count(trimmed, "\n") + 1, bytesLen, true
}

func clampMemoryContent(raw string, maxLines, maxBytes int) (string, bool) {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	truncated := false
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[:maxLines]
		truncated = true
	}
	joined := strings.Join(lines, "\n")
	if maxBytes > 0 && len(joined) > maxBytes {
		runes := []rune(joined)
		for len(string(runes)) > maxBytes && len(runes) > 0 {
			runes = runes[:len(runes)-1]
		}
		joined = string(runes)
		truncated = true
	}
	return strings.TrimSpace(joined), truncated
}
