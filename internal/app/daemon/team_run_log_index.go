package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

const (
	maxRunLogIndexEntries = 2048
	maxRunLogIndexBytes   = 2 << 20
)

// This lock only protects diagnostic index read-modify-write. Callers must take
// their runtime snapshots before entering it; no application/runtime locks or
// callbacks are acquired while index I/O is in progress.
var runLogIndexMu sync.Mutex

type runLogIndexEntry struct {
	RunID      string    `json:"runId"`
	LogPath    string    `json:"logPath"`
	RecordedAt time.Time `json:"recordedAt"`
}

func runLogIndexPath(paths relayruntime.Paths) string {
	if strings.TrimSpace(paths.StateDir) == "" {
		return ""
	}
	return filepath.Join(paths.StateDir, "diagnostics", "local-run-logs.json")
}

func readRunLogIndex(path string) ([]runLogIndexEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRunLogIndexBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRunLogIndexBytes {
		return nil, fmt.Errorf("run log index exceeds size limit")
	}
	var entries []runLogIndexEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func writeRunLogIndex(paths relayruntime.Paths, runID, carrierID string) error {
	path := runLogIndexPath(paths)
	if path == "" || strings.TrimSpace(runID) == "" || strings.TrimSpace(carrierID) == "" {
		return nil
	}
	logPath, err := filepath.Abs(relayruntime.HeadlessLogPath(paths, carrierID))
	if err != nil {
		return err
	}
	runLogIndexMu.Lock()
	defer runLogIndexMu.Unlock()
	existing, err := readRunLogIndex(path)
	if err != nil && !os.IsNotExist(err) {
		// A corrupt diagnostic index must be recoverable by the next successful launch.
		existing = nil
	}
	entries := []runLogIndexEntry{{RunID: runID, LogPath: logPath, RecordedAt: time.Now().UTC()}}
	for _, entry := range existing {
		if entry.RunID == runID || len(entries) >= maxRunLogIndexEntries {
			continue
		}
		if _, err := os.Stat(entry.LogPath); os.IsNotExist(err) {
			continue
		}
		entries = append(entries, entry)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].RecordedAt.After(entries[j].RecordedAt) })
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	for len(data) > maxRunLogIndexBytes && len(entries) > 1 {
		entries = entries[:len(entries)/2]
		data, err = json.Marshal(entries)
		if err != nil {
			return err
		}
	}
	if len(data) > maxRunLogIndexBytes {
		return fmt.Errorf("run log reference exceeds index size limit")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o600)
}

func (a *App) recordLocalRunLog(runID, carrierID string) {
	paths := a.snapshotHeadlessRuntime().Paths
	if err := writeRunLogIndex(paths, runID, carrierID); err != nil {
		log.Printf("local diagnostic run-log index unavailable: run=%s err=%v", runID, err)
	}
}

func lookupRunLogIndex(paths relayruntime.Paths, runID string) string {
	entries, err := readRunLogIndex(runLogIndexPath(paths))
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.RunID == runID {
			if info, err := os.Stat(entry.LogPath); err == nil && info.Mode().IsRegular() {
				return entry.LogPath
			}
		}
	}
	return ""
}
