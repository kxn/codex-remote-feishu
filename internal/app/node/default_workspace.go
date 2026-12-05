package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

const defaultWorkspaceMarker = ".codex-team-default.json"

var errForeignOrCorruptWorkspaceMarker = errors.New("foreign or corrupt workspace migration marker")

type defaultWorkspaceStamp struct {
	Version      int    `json:"version"`
	ProjectID    string `json:"project_id"`
	RoleID       string `json:"role_id,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
	Source       string `json:"source,omitempty"`
	LegacyCopied bool   `json:"legacy_copied,omitempty"`
}

var defaultWorkspaceLocks sync.Map

// PrepareDefaultWorkspace creates a project-owned default base, then forks that
// base for isolated tasks. Legacy role data is copied only with explicit project
// provenance; DM and older Hub requests retain the personal workspace contract.
func PrepareDefaultWorkspace(ctx context.Context, cfg NodeConfig, req team.PrepareRunRequest, legacyRoleWorkspace string) (dir string, migrated bool, notice string, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", false, "", err
	}
	cfg = cfg.Normalized("")
	if !req.ProjectWorkspace || strings.EqualFold(strings.TrimSpace(req.Mode), "dm") {
		if err := os.MkdirAll(legacyRoleWorkspace, 0755); err != nil {
			return "", false, "", err
		}
		return legacyRoleWorkspace, false, "", nil
	}
	if strings.TrimSpace(req.ProjectID) == "" || strings.TrimSpace(req.RoleID) == "" {
		return "", false, "", fmt.Errorf("project and role identity are required for an isolated default workspace")
	}
	projectToken := defaultWorkspaceToken(req.ProjectID, "project")
	roleToken := defaultWorkspaceToken(req.RoleID, "role")
	root := filepath.Join(cfg.WorkspaceRootDir, projectToken, "default")
	base := filepath.Join(root, "roles", roleToken)
	taskID := team.ExecutionWorkspaceTaskID(req.TaskID, req.TaskIsolated)
	target := ""
	recovery := ""
	if taskID != "" {
		taskToken := defaultWorkspaceToken(taskID, "task")
		target = filepath.Join(root, "tasks", taskToken)
		recovery = filepath.Join(root, "task-recovery", taskToken)
		stamp := defaultWorkspaceStamp{Version: 1, ProjectID: req.ProjectID, TaskID: taskID}
		if defaultWorkspaceReady(target, stamp) {
			return target, false, "", nil
		}
		if defaultWorkspaceReady(recovery, stamp) {
			return recovery, false, "", nil
		}
	}
	key, _ := filepath.Abs(base)
	entry, _ := defaultWorkspaceLocks.LoadOrStore(key, &sync.Mutex{})
	mu := entry.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if target != "" {
		tKey, _ := filepath.Abs(target)
		if tKey != key {
			tEntry, _ := defaultWorkspaceLocks.LoadOrStore(tKey, &sync.Mutex{})
			tMu := tEntry.(*sync.Mutex)
			tMu.Lock()
			defer tMu.Unlock()
		}
		stamp := defaultWorkspaceStamp{Version: 1, ProjectID: req.ProjectID, TaskID: taskID}
		if defaultWorkspaceReady(target, stamp) {
			return target, false, "", nil
		}
		if defaultWorkspaceReady(recovery, stamp) {
			return recovery, false, "", nil
		}
	}
	eligible := sameDefaultWorkspace(req.PreviousWorktreePath, legacyRoleWorkspace) && usableDefaultWorkspace(legacyRoleWorkspace)
	source := ""
	if eligible {
		source = legacyRoleWorkspace
	}
	baseStamp := defaultWorkspaceStamp{Version: 1, ProjectID: req.ProjectID, RoleID: req.RoleID, Source: source, LegacyCopied: eligible}
	created, baseErr := ensureDefaultWorkspace(ctx, base, source, baseStamp)
	if baseErr != nil {
		if ctx.Err() != nil {
			return "", false, "", ctx.Err()
		}
		if errors.Is(baseErr, errForeignOrCorruptWorkspaceMarker) {
			return "", false, "", baseErr
		}
		if taskID != "" {
			return "", false, "", fmt.Errorf("task workspace initialization can be retried after project base recovery; base and legacy data were preserved: %w", baseErr)
		}
		if eligible {
			return legacyRoleWorkspace, false, fmt.Sprintf("项目默认工作区迁移尚未完成，本轮继续使用已知旧目录 `%s`。原目录未改动，未留下半迁移目标。原因：%v。排除复制问题后重新触发任务会重试迁移。", legacyRoleWorkspace, baseErr), nil
		}
		if usableDefaultWorkspace(base) {
			return base, false, fmt.Sprintf("本轮继续使用现有项目工作目录 `%s`，未覆盖其中内容；初始化标记待恢复。原因：%v。请检查该目录后重试。", base, baseErr), nil
		}
		return "", false, "", baseErr
	}
	migrated = created && eligible
	if migrated {
		notice = fmt.Sprintf("已将本项目曾使用的旧角色目录 `%s` 完整复制到独立项目工作区 `%s`；原目录保持原样。后续使用项目副本，不会重复覆盖当前项目修改。", legacyRoleWorkspace, base)
	}
	if taskID == "" {
		return base, migrated, notice, nil
	}

	taskStamp := defaultWorkspaceStamp{Version: 1, ProjectID: req.ProjectID, TaskID: taskID, Source: base}
	taskCreated, taskErr := ensureDefaultWorkspace(ctx, target, base, taskStamp)
	if taskErr != nil {
		if ctx.Err() != nil {
			return "", false, "", ctx.Err()
		}
		if defaultWorkspaceReady(target, taskStamp) {
			return target, migrated, joinDefaultNotice(notice, fmt.Sprintf("任务继续使用已完成的独立目录 `%s`；初始化检查需重试：%v。", target, taskErr)), nil
		}
		if _, retryErr := ensureDefaultWorkspace(ctx, recovery, base, taskStamp); retryErr == nil {
			return recovery, migrated, joinDefaultNotice(notice, fmt.Sprintf("任务原目标 `%s` 初始化失败，已从项目base建立完整独立恢复副本 `%s`，不会共用base运行。原目标和base保持原样。原失败原因：%v。", target, recovery, taskErr)), nil
		} else {
			return "", false, "", fmt.Errorf("task workspace initialization is retryable; no complete independent task copy is available, base and legacy data preserved: %v; recovery copy: %w", taskErr, retryErr)
		}
	}
	if taskCreated {
		notice = joinDefaultNotice(notice, fmt.Sprintf("任务独立目录 `%s` 已从本项目/角色base `%s` 复制；后续新任务从base初始化，不透明复制其他任务的未交接成果。", target, base))
	}
	return target, migrated, notice, nil
}

func ensureDefaultWorkspace(ctx context.Context, target, source string, stamp defaultWorkspaceStamp) (bool, error) {
	if info, err := os.Lstat(target); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("workspace target is not an independent directory: %s", target)
		}
		raw, err := os.ReadFile(filepath.Join(target, defaultWorkspaceMarker))
		if err == nil {
			var previous defaultWorkspaceStamp
			if err := json.Unmarshal(raw, &previous); err != nil {
				return false, fmt.Errorf("%w: %v", errForeignOrCorruptWorkspaceMarker, err)
			}
			if previous.Version == 1 && previous.ProjectID == stamp.ProjectID && previous.TaskID == stamp.TaskID && (stamp.TaskID != "" || previous.RoleID == stamp.RoleID) {
				return false, nil
			}
			return false, fmt.Errorf("%w: %s", errForeignOrCorruptWorkspaceMarker, target)
		}
		if !os.IsNotExist(err) {
			return false, err
		}
		entries, err := os.ReadDir(target)
		if err != nil {
			return false, err
		}
		if len(entries) != 0 {
			return false, fmt.Errorf("existing unmarked workspace content was left unchanged: %s", target)
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if source != "" && defaultPathWithin(source, target) {
		return false, fmt.Errorf("migration destination %s is inside the source %s", target, source)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return false, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(target), ".default-workspace-*")
	if err != nil {
		return false, err
	}
	defer removeDefaultStagingDir(stage)
	tree := filepath.Join(stage, "workspace")
	if source != "" {
		if err := copyDefaultWorkspace(ctx, source, tree, target); err != nil {
			return false, err
		}
	} else if err := os.MkdirAll(tree, 0755); err != nil {
		return false, err
	}
	raw, err := json.Marshal(stamp)
	if err != nil {
		return false, err
	}
	if err := atomicfile.Write(filepath.Join(tree, defaultWorkspaceMarker), raw, 0600); err != nil {
		return false, err
	}
	if err := ignoreDefaultWorkspaceMarker(ctx, tree); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, err := os.Lstat(target); err == nil {
		if err := os.Remove(target); err != nil {
			return false, err
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := os.Rename(tree, target); err != nil {
		return false, fmt.Errorf("commit default workspace migration: %w", err)
	}
	return true, nil
}

func removeDefaultStagingDir(stage string) {
	_ = filepath.WalkDir(stage, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0700)
		}
		return nil
	})
	_ = os.RemoveAll(stage)
}

func usableDefaultWorkspace(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func sameDefaultWorkspace(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ai, ae := os.Stat(a)
	bi, be := os.Stat(b)
	if ae == nil && be == nil && os.SameFile(ai, bi) {
		return true
	}
	aa, ae := filepath.Abs(a)
	bb, be := filepath.Abs(b)
	return ae == nil && be == nil && filepath.Clean(aa) == filepath.Clean(bb)
}

func defaultPathWithin(parent, child string) bool {
	a, err := resolvedDefaultPath(parent)
	if err != nil {
		return false
	}
	b, err := resolvedDefaultPath(child)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(a, b)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Resolve the existing prefix too, so a not-yet-created destination under a
// symlink cannot place its staging tree back inside the source being copied.
func resolvedDefaultPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	probe := absolute
	var remaining []string
	for {
		if real, err := filepath.EvalSymlinks(probe); err == nil {
			for i := len(remaining) - 1; i >= 0; i-- {
				real = filepath.Join(real, remaining[i])
			}
			return real, nil
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return absolute, nil
		}
		remaining = append(remaining, filepath.Base(probe))
		probe = parent
	}
}

func defaultWorkspaceToken(raw, fallback string) string {
	clean := sanitizeNodeToken(raw, fallback)
	if clean == strings.TrimSpace(raw) {
		return clean
	}
	sum := sha256.Sum256([]byte(raw))
	return clean + "-" + hex.EncodeToString(sum[:6])
}

func joinDefaultNotice(a, b string) string {
	if a == "" {
		return b
	}
	return a + "\n\n" + b
}

func defaultWorkspaceReady(path string, want defaultWorkspaceStamp) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(path, defaultWorkspaceMarker))
	if err != nil {
		return false
	}
	var stamp defaultWorkspaceStamp
	if json.Unmarshal(raw, &stamp) != nil {
		return false
	}
	return stamp.Version == 1 && stamp.ProjectID == want.ProjectID && stamp.TaskID == want.TaskID && (want.TaskID != "" || stamp.RoleID == want.RoleID)
}
