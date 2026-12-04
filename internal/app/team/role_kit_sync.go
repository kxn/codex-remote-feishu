package team

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/kxn/codex-remote-feishu/internal/atomicfile"
)

const roleKitManifestFile = ".hub-kit-manifest.json"

var roleKitLocks sync.Map

func lockRoleKit(home string) func() {
	key, _ := filepath.Abs(home)
	mu, _ := roleKitLocks.LoadOrStore(key, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

func kitHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// CollectRoleKitSyncManifest returns the portable portion of a role kit.
func CollectRoleKitSyncManifest(home string) ([]RoleKitSyncItem, error) {
	items, _, err := CollectRoleKitSyncManifestWithWarnings(home)
	return items, err
}

// CollectRoleKitSyncManifestWithWarnings lets valid work continue when native or
// large dependencies need installation on the execution node. Omitted entries
// are reported and must not be interpreted as source deletions.
func CollectRoleKitSyncManifestWithWarnings(home string) ([]RoleKitSyncItem, []string, error) {
	unlock := lockRoleKit(home)
	defer unlock()
	var items []RoleKitSyncItem
	var warnings []string
	var total int64
	for _, dir := range []string{"skills", "bin", "tools"} {
		err := filepath.WalkDir(filepath.Join(home, dir), func(path string, entry fs.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("未同步 %s：%v；在执行节点修复或安装所需依赖", path, err))
				return nil
			}
			name := entry.Name()
			if entry.IsDir() {
				if name == ".git" || name == "__pycache__" || name == ".cache" {
					return filepath.SkipDir
				}
				if name == "node_modules" || name == "venv" || name == ".venv" {
					warnings = append(warnings, fmt.Sprintf("%s 属于节点原生环境；请在当前执行节点按需安装依赖后继续任务", path))
					return filepath.SkipDir
				}
				return nil
			}
			if dir == "bin" && (name == "teamctl" || name == "teamctl.exe" || name == "teamctl.cmd") {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("无法同步 %s：%v", path, err))
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				resolved, err := filepath.EvalSymlinks(path)
				rel, relErr := filepath.Rel(home, resolved)
				if err != nil || relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					warnings = append(warnings, fmt.Sprintf("%s 链接到源机器环境；请在当前执行节点安装对应工具后继续任务", path))
					return nil
				}
				info, err = os.Stat(resolved)
				if err != nil || !info.Mode().IsRegular() {
					warnings = append(warnings, fmt.Sprintf("%s 的链接依赖需在当前执行节点安装", path))
					return nil
				}
			}
			if !info.Mode().IsRegular() || info.Size() > 8<<20 || len(items) >= 1024 || total+info.Size() > 32<<20 {
				warnings = append(warnings, fmt.Sprintf("%s 未内联同步；保留节点已安装版本，按需通过 Exchange 传递或在节点安装依赖", path))
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("无法同步 %s：%v；保留当前节点版本", path, err))
				return nil
			}
			rel, err := filepath.Rel(home, path)
			if err != nil {
				return err
			}
			items = append(items, RoleKitSyncItem{Kind: dir, Name: name, RelPath: filepath.ToSlash(rel), Content: data, SHA256: kitHash(data), Mode: uint32(info.Mode().Perm())})
			total += int64(len(data))
			return nil
		})
		if err != nil {
			return nil, warnings, err
		}
	}
	return items, warnings, nil
}

func roleKitSyncPath(home, rel string) (string, error) {
	rel = strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	parts := strings.Split(rel, "/")
	if len(parts) < 2 || (parts[0] != "skills" && parts[0] != "bin" && parts[0] != "tools") {
		return "", fmt.Errorf("invalid role kit path %q", rel)
	}
	path := home
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, ":\x00") {
			return "", fmt.Errorf("invalid role kit path %q", rel)
		}
		path = filepath.Join(path, part)
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("role kit path %q traverses a symlink", rel)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return path, nil
}

type kitFingerprint struct {
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode"`
}

const roleKitWarningsFile = ".hub-kit-warnings.json"
const roleKitPendingDir = ".hub-kit-pending"

func kitMode(mode uint32) uint32 {
	mode &= 0777
	if mode == 0 {
		return 0644
	}
	return mode
}

func sameKitFile(a, b kitFingerprint) bool {
	return a.SHA256 == b.SHA256 && (runtime.GOOS == "windows" || a.Mode == b.Mode)
}

// MaterializeRoleKit reconciles complete Hub templates while preserving assets
// installed or edited on the execution node.
func MaterializeRoleKit(home string, items []RoleKitSyncItem) error {
	return ReconcileRoleKit(home, items, false, nil)
}

// ReconcileRoleKit stages a conflicting incoming toolkit and exposes an actionable
// report. The current toolkit remains usable so ordinary work can continue.
func ReconcileRoleKit(home string, items []RoleKitSyncItem, partial bool, warnings []string) error {
	unlock := lockRoleKit(home)
	defer unlock()
	previous := map[string]kitFingerprint{}
	manifestPath := filepath.Join(home, roleKitManifestFile)
	if raw, err := os.ReadFile(manifestPath); err == nil {
		if err = json.Unmarshal(raw, &previous); err != nil {
			previous = map[string]kitFingerprint{}
			warnings = append(warnings, "工具同步基线损坏，已保留现有工具并重新建立非破坏性基线："+err.Error())
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	next := map[string]kitFingerprint{}
	type change struct {
		path string
		item *RoleKitSyncItem
	}
	var changes []change
	var conflicts []string
	for i := range items {
		item := &items[i]
		rel := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.ReplaceAll(item.RelPath, "\\", "/"))))
		path, err := roleKitSyncPath(home, item.RelPath)
		if err != nil {
			return err
		}
		wanted := kitFingerprint{SHA256: kitHash(item.Content), Mode: kitMode(item.Mode)}
		if _, exists := next[rel]; exists || (item.SHA256 != "" && item.SHA256 != wanted.SHA256) {
			return fmt.Errorf("duplicate or corrupt role kit item %q", rel)
		}
		next[rel] = wanted
		data, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			current := kitFingerprint{SHA256: kitHash(data), Mode: uint32(info.Mode().Perm())}
			old, managed := previous[rel]
			if sameKitFile(current, wanted) || (managed && sameKitFile(old, wanted)) {
				continue
			}
			if current.SHA256 != wanted.SHA256 && (!managed || !sameKitFile(current, old)) {
				conflicts = append(conflicts, rel+"：节点与 Hub 都有修改，保留当前节点版本")
				continue
			}
		}
		changes = append(changes, change{path: path, item: item})
	}
	for rel, old := range previous {
		if _, exists := next[rel]; exists {
			continue
		}
		if partial {
			next[rel] = old
			continue
		}
		path, err := roleKitSyncPath(home, rel)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !sameKitFile(kitFingerprint{SHA256: kitHash(data), Mode: uint32(info.Mode().Perm())}, old) {
			conflicts = append(conflicts, rel+"：Hub 已删除但节点有修改，保留节点版本")
			continue
		}
		changes = append(changes, change{path: path})
	}
	if len(conflicts) > 0 {
		pending := filepath.Join(home, roleKitPendingDir)
		if err := os.MkdirAll(pending, 0700); err != nil {
			return err
		}
		for _, item := range items {
			path, err := roleKitSyncPath(pending, item.RelPath)
			if err != nil {
				return err
			}
			if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if err = atomicfile.Write(path, item.Content, os.FileMode(kitMode(item.Mode))); err != nil {
				return err
			}
		}
		raw, _ := json.Marshal(next)
		if err := atomicfile.Write(filepath.Join(pending, roleKitManifestFile), raw, 0600); err != nil {
			return err
		}
		warnings = append(warnings, conflicts...)
		warnings = append(warnings, "任务继续使用现有工具箱；Hub 新版本位于 "+pending+"，请按任务需要比较、合并或重新安装工具后继续执行")
		return writeRoleKitWarnings(home, warnings)
	}
	for _, c := range changes {
		if c.item == nil {
			if err := os.Remove(c.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(c.path), 0755); err != nil {
			return err
		}
		if err := atomicfile.Write(c.path, c.item.Content, os.FileMode(kitMode(c.item.Mode))); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err = atomicfile.Write(manifestPath, raw, 0600); err != nil {
		return err
	}
	return writeRoleKitWarnings(home, warnings)
}

func writeRoleKitWarnings(home string, warnings []string) error {
	raw, err := json.Marshal(warnings)
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(home, roleKitWarningsFile), raw, 0600)
}

func ReadRoleKitSyncWarnings(home string) []string {
	var warnings []string
	raw, err := os.ReadFile(filepath.Join(home, roleKitWarningsFile))
	if err == nil {
		_ = json.Unmarshal(raw, &warnings)
	}
	return warnings
}

func FormatRoleKitSyncWarnings(home string, warnings []string) string {
	if len(warnings) == 0 {
		return ""
	}
	var lines []string
	for i, warning := range warnings {
		if i >= 8 {
			break
		}
		runes := []rune(warning)
		if len(runes) > 240 {
			warning = string(runes[:240]) + "…"
		}
		lines = append(lines, warning)
	}
	if len(warnings) > len(lines) {
		lines = append(lines, fmt.Sprintf("共 %d 项同步反馈，完整信息：%s", len(warnings), filepath.Join(home, roleKitWarningsFile)))
	}
	return strings.Join(lines, "\n")
}
