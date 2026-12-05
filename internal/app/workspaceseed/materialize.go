// Package workspaceseed applies immutable seed snapshots without overwriting role work.
package workspaceseed

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/app/workspacestatus"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

const MarkerFilename = ".seed-object-id"
const manifestFilename = ".seed-manifest.json"

// IsMetadataFilename identifies seed bookkeeping excluded when publishing a new snapshot.
func IsMetadataFilename(name string) bool {
	return name == MarkerFilename || name == manifestFilename || name == workspacestatus.Directory
}

// Loader writes the requested Exchange archive to archivePath, without changing the workspace.
type Loader func(ctx context.Context, objectID, archivePath string) error

type manifest struct {
	Version int                    `json:"version"`
	SeedID  string                 `json:"seed_id"`
	Files   map[string]fingerprint `json:"files"`
	Dirs    []string               `json:"dirs,omitempty"`
}

type fingerprint struct {
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode"`
}

var workspaceLocks sync.Map

// Materialize reconciles only files owned by the previous seed. Local additions
// and edits survive. Conflicting new source is retained beside the workspace with
// an agent-visible report; failed refreshes can continue with verified old input.
// Archive download/extraction and the replacement tree are staged beside workDir.
func Materialize(ctx context.Context, workDir, seedID string, load Loader) error {
	if ctx == nil {
		ctx = context.Background()
	}
	workDir = filepath.Clean(workDir)
	seedID = strings.TrimPrefix(strings.TrimSpace(seedID), "exchange://")
	if seedID == "" || workDir == "." {
		return fmt.Errorf("seed id, workspace and loader are required")
	}
	lockKey, err := filepath.Abs(workDir)
	if err != nil {
		return err
	}
	entry, _ := workspaceLocks.LoadOrStore(lockKey, &sync.Mutex{})
	mu := entry.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if info, err := os.Lstat(workDir); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("seed workspace is not a real directory: %s", workDir)
	}
	oldIDRaw, _ := os.ReadFile(filepath.Join(workDir, MarkerFilename))
	oldID := strings.TrimSpace(string(oldIDRaw))
	var old manifest
	var baselineErr error
	raw, readErr := os.ReadFile(filepath.Join(workDir, manifestFilename))
	if readErr == nil {
		if err := json.Unmarshal(raw, &old); err != nil || old.Version != 1 || old.SeedID != oldID {
			baselineErr = fmt.Errorf("invalid seed baseline for %s", workDir)
		}
		if oldID == seedID && baselineErr == nil {
			return workspacestatus.Write(workDir, "seed", "")
		}
	}
	useExisting := func(reason error) error {
		if oldID == "" || baselineErr != nil {
			return reason
		}
		notice := fmt.Sprintf("## Seed暂时使用旧源版本\n当前仍使用已验证快照 `%s`，请求的新快照 `%s` 尚未成功取得/应用，不代表已更新。当前文件及角色成果保留，可以继续基于旧版本执行。\n失败原因：%v\n请检查节点连接/Exchange对象后重新触发本任务，系统会重试同一快照；需要新资料时可执行 `teamctl exchange get exchange://%s --out seed-retry.tar.gz` 后在独立目录检查。", oldID, seedID, reason, seedID)
		return workspacestatus.Write(workDir, "seed", notice)
	}
	if load == nil {
		return useExisting(fmt.Errorf("seed loader is unavailable"))
	}
	if err := os.MkdirAll(filepath.Dir(workDir), 0755); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(filepath.Dir(workDir), ".seed-update-*")
	if err != nil {
		return err
	}
	keepStaging := false
	defer func() {
		if !keepStaging {
			_ = os.RemoveAll(staging)
		}
	}()
	if oldID != "" && readErr != nil {
		old, err = loadSnapshot(ctx, load, oldID, filepath.Join(staging, "baseline"))
		if err != nil {
			baselineErr = fmt.Errorf("cannot recover previous seed baseline: %w", err)
		}
	}
	next, err := loadSnapshot(ctx, load, seedID, filepath.Join(staging, "next"))
	if err != nil {
		return useExisting(err)
	}
	recoverWithIncoming := func(reason error) error {
		incoming, err := retainIncomingSeed(ctx, workDir, seedID, filepath.Join(staging, "next", "files"))
		if err != nil {
			return err
		}
		notice := fmt.Sprintf("## Seed新源待整合\n当前工作目录和角色已有改动保持原样，可以继续任务。当前基线 `%s`，请求版本 `%s` 尚未合入当前目录。\n新源完整快照保存在 `%s`；请比较新源与当前文件、选择性整合并验证。不要覆盖角色已有成果。\n原因：%v\n后续重新触发任务会重新尝试；也可用 `teamctl exchange get exchange://%s --out seed-retry.tar.gz` 重新下载并在独立目录检查。", oldID, seedID, incoming, reason, seedID)
		return workspacestatus.Write(workDir, "seed", notice)
	}
	if baselineErr != nil {
		return recoverWithIncoming(baselineErr)
	}
	if err := validateDirectories(workDir, next.Dirs, old.Files, next.Files); err != nil {
		return recoverWithIncoming(err)
	}
	changes, err := planChanges(workDir, old.Files, next.Files, old.Dirs)
	if err != nil {
		return recoverWithIncoming(err)
	}
	replacement := filepath.Join(staging, "workspace")
	if err := cloneWorkspace(ctx, workDir, replacement); err != nil {
		return useExisting(err)
	}
	oldDirectories := map[string]bool{}
	for _, rel := range old.Dirs {
		oldDirectories[rel] = true
	}
	for _, rel := range changes {
		if _, managed := old.Files[rel]; !managed || oldDirectories[rel] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		target := filepath.Join(replacement, filepath.FromSlash(rel))
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := removeObsoleteEmptyDirectories(replacement, old.Dirs, next.Dirs); err != nil {
		return err
	}
	for _, rel := range changes {
		if !oldDirectories[rel] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		target := filepath.Join(replacement, filepath.FromSlash(rel))
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	for _, rel := range next.Dirs {
		if err := os.MkdirAll(filepath.Join(replacement, filepath.FromSlash(rel)), 0755); err != nil {
			return err
		}
	}
	for _, rel := range changes {
		if _, exists := next.Files[rel]; exists {
			if err := copyFile(filepath.Join(staging, "next", "files", filepath.FromSlash(rel)), filepath.Join(replacement, filepath.FromSlash(rel))); err != nil {
				return err
			}
		}
	}
	if err := workspacestatus.Write(replacement, "seed", ""); err != nil {
		return err
	}
	nextRaw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(replacement, manifestFilename), nextRaw, 0644); err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(replacement, MarkerFilename), []byte(seedID+"\n"), 0644); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	previous := filepath.Join(staging, "previous")
	hadPrevious := false
	if _, err := os.Lstat(workDir); err == nil {
		if err := os.Rename(workDir, previous); err != nil {
			return fmt.Errorf("stage previous seed workspace: %w", err)
		}
		hadPrevious = true
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(replacement, workDir); err != nil {
		if hadPrevious {
			if rollbackErr := os.Rename(previous, workDir); rollbackErr != nil {
				keepStaging = true
				return fmt.Errorf("seed replacement failed: %v; restore failed: %v; original workspace retained at %s", err, rollbackErr, previous)
			}
		}
		return fmt.Errorf("replace seed workspace: %w", err)
	}
	return nil
}
