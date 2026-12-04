// Package workspacestatus exposes recoverable workspace synchronization facts to agents.
package workspacestatus

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

const Directory = ".codex-team-sync"

// Write records a recoverable condition. Empty content clears that condition.
func Write(workDir, kind, content string) error {
	if kind == "" || strings.ContainsAny(kind, "/\\.") {
		return fmt.Errorf("invalid workspace status kind %q", kind)
	}
	path := filepath.Join(workDir, Directory, kind+".md")
	if strings.TrimSpace(content) == "" {
		err := os.Remove(path)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicfile.Write(path, []byte(strings.TrimSpace(content)+"\n"), 0600)
}

// Read returns current warnings for injection into the next run's briefing.
func Read(workDir string) string {
	if strings.TrimSpace(workDir) == "" {
		return ""
	}
	entries, err := os.ReadDir(filepath.Join(workDir, Directory))
	if err != nil {
		return ""
	}
	var parts []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(workDir, Directory, entry.Name()))
		if err == nil && strings.TrimSpace(string(raw)) != "" {
			parts = append(parts, string(raw))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "[工作区同步状态：可继续任务，以下事项需要处理]\n" + strings.Join(parts, "\n")
}
