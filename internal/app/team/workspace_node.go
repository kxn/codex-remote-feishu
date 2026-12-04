package team

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
)

// WorkspaceBinder binds a local or `<node_id>:<path>` authoritative workspace to a project.
type WorkspaceBinder func(ctx context.Context, projectID, rawSpec string) (Project, string, error)

// ProjectWorkspaceBinding stores normalized authoritative workspace metadata for a project.
type ProjectWorkspaceBinding struct {
	WorkspaceRoot          string
	RepoOrigin             string
	PrimaryWorkspaceNodeID string
	GitRelayBareDir        string
	SeedObjectID           string
	WorkspaceKind          string
	HeadSHA                string
}

// ParseNodeWorkspaceSpec splits `<node_id>:<path>` from plain local paths while
// preserving Windows drive letters such as `D:\repos\app`.
func ParseNodeWorkspaceSpec(raw string) (nodeID string, path string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return LocalNodeID, ""
	}
	if strings.HasPrefix(trimmed, LocalNodeID+":") {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, LocalNodeID+":"))
		return LocalNodeID, rest
	}
	// Windows drive letter path (e.g. "C:\work" or "D:/repo")
	if len(trimmed) >= 2 && isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return LocalNodeID, trimmed
	}
	colon := strings.IndexByte(trimmed, ':')
	if colon > 1 {
		prefix := strings.TrimSpace(trimmed[:colon])
		rest := strings.TrimSpace(trimmed[colon+1:])
		lower := strings.ToLower(prefix)
		if rest != "" && !strings.HasPrefix(rest, "//") &&
			lower != "http" && lower != "https" && lower != "file" && lower != "ftp" &&
			isValidWorkspaceNodePrefix(prefix) {
			return prefix, rest
		}
	}
	return LocalNodeID, trimmed
}

// FormatNodeWorkspaceSpec returns a human-readable workspace spec (`<node_id>:<path>` for remote).
func FormatNodeWorkspaceSpec(nodeID, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	norm := NormalizeNodeID(nodeID)
	if norm == LocalNodeID {
		return path
	}
	return norm + ":" + path
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isValidWorkspaceNodePrefix(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		valid := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.'
		if i == 0 && !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')) {
			return false
		}
		if !valid {
			return false
		}
	}
	return true
}

// UpdateProjectWorkspaceBinding updates project authoritative workspace fields,
// resets stale per-role/task worktrees when the authoritative source changes, and records
// the primary node in project_node_workspaces.
func (s *Store) UpdateProjectWorkspaceBinding(ctx context.Context, projectID string, binding ProjectWorkspaceBinding) (Project, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return Project{}, ErrInvalidArgument
	}
	nodeID := NormalizeNodeID(binding.PrimaryWorkspaceNodeID)
	wsRoot := strings.TrimSpace(binding.WorkspaceRoot)
	repoOrigin := strings.TrimSpace(binding.RepoOrigin)
	bareDir := strings.TrimSpace(binding.GitRelayBareDir)
	seedObjID := strings.TrimSpace(binding.SeedObjectID)
	kind := strings.TrimSpace(binding.WorkspaceKind)
	if kind == "" {
		if bareDir != "" {
			kind = "git"
		} else if wsRoot != "" {
			kind = "non_git"
		} else {
			kind = "none"
		}
	}

	var updated Project
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		prev, err := getProjectTx(ctx, tx, projectID)
		if err != nil {
			return err
		}
		nowStr := formatTime(s.nowUTC())
		if _, err := tx.ExecContext(ctx, `
			UPDATE projects
			SET workspace_root = ?,
			    repo_origin = ?,
			    primary_workspace_node_id = ?,
			    git_relay_bare_dir = ?,
			    seed_object_id = ?,
			    updated_at = ?
			WHERE id = ?
		`, wsRoot, repoOrigin, nodeID, bareDir, seedObjID, nowStr, projectID); err != nil {
			return err
		}
		if prev.SeedObjectID != "" && prev.SeedObjectID != seedObjID {
			// The current seed is a live project resource. Only start its retirement
			// grace once the last project releases it, atomically with the rebind.
			if _, err := tx.ExecContext(ctx, `
				UPDATE exchange_objects SET expires_at = ?
				WHERE id = ? AND scope = 'seed' AND pinned = 0 AND deleted_at = ''
				  AND NOT EXISTS (
				      SELECT 1 FROM projects WHERE projects.seed_object_id = exchange_objects.id
				  )
			`, formatTime(s.nowUTC().Add(SeedRetirementGrace)), prev.SeedObjectID); err != nil {
				return err
			}
		}
		if prev.WorkspaceRoot != wsRoot || NormalizeNodeID(prev.PrimaryWorkspaceNodeID) != nodeID || prev.GitRelayBareDir != bareDir || prev.SeedObjectID != seedObjID {
			if _, err := tx.ExecContext(ctx, `UPDATE project_members SET worktree_path = '' WHERE project_id = ?`, projectID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET worktree_path = '' WHERE project_id = ?`, projectID); err != nil {
				return err
			}
		}
		if prev.WorkspaceRoot != wsRoot || NormalizeNodeID(prev.PrimaryWorkspaceNodeID) != nodeID || prev.RepoOrigin != repoOrigin {
			if _, err := tx.ExecContext(ctx, `UPDATE project_members SET native_session_id = '', session_turn_count = 0, session_started_at = '' WHERE project_id = ?`, projectID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET native_session_id = '' WHERE project_id = ?`, projectID); err != nil {
				return err
			}
		}
		if wsRoot != "" {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO project_node_workspaces (
					project_id, node_id, workspace_kind, local_root_path, last_verified_sha, sync_status, updated_at
				) VALUES (?, ?, ?, ?, ?, 'ready', ?)
				ON CONFLICT(project_id, node_id) DO UPDATE SET
					workspace_kind = excluded.workspace_kind,
					local_root_path = excluded.local_root_path,
					last_verified_sha = excluded.last_verified_sha,
					sync_status = excluded.sync_status,
					updated_at = excluded.updated_at
			`, projectID, nodeID, kind, wsRoot, strings.TrimSpace(binding.HeadSHA), nowStr); err != nil {
				return err
			}
		}
		updated, err = getProjectTx(ctx, tx, projectID)
		return err
	})
	return updated, err
}

func (c *Coordinator) SetWorkspaceBinder(fn WorkspaceBinder) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.workspaceBinderFn = fn
	c.mu.Unlock()
}

// BindProjectWorkspace validates and binds a local path or `<node_id>:<path>` to projectID.
func (c *Coordinator) BindProjectWorkspace(ctx context.Context, projectID, rawSpec string) (Project, string, error) {
	if c == nil || c.store == nil {
		return Project{}, "", fmt.Errorf("coordinator unavailable")
	}
	c.mu.Lock()
	binder := c.workspaceBinderFn
	c.mu.Unlock()
	if binder != nil {
		return binder(ctx, projectID, rawSpec)
	}
	nodeID, wsPath := ParseNodeWorkspaceSpec(rawSpec)
	if nodeID != LocalNodeID {
		return Project{}, "", fmt.Errorf("未启用多机节点服务或无法访问节点 `%s`", nodeID)
	}
	if strings.TrimSpace(wsPath) == "" {
		proj, err := c.store.UpdateProjectWorkspaceBinding(ctx, projectID, ProjectWorkspaceBinding{
			PrimaryWorkspaceNodeID: LocalNodeID,
			WorkspaceKind:          "none",
		})
		return proj, "已解除项目工作区绑定，将使用团队默认隔离目录。", err
	}
	cleanPath := filepath.Clean(wsPath)
	if vErr := ValidateWorkspacePath(ctx, cleanPath); vErr != nil {
		return Project{}, "", vErr
	}
	kind := "non_git"
	if isGitWorkTree(ctx, cleanPath) {
		kind = "git"
	}
	proj, err := c.store.UpdateProjectWorkspaceBinding(ctx, projectID, ProjectWorkspaceBinding{
		WorkspaceRoot:          cleanPath,
		PrimaryWorkspaceNodeID: LocalNodeID,
		WorkspaceKind:          kind,
	})
	if err != nil {
		return Project{}, "", err
	}
	return proj, fmt.Sprintf("已更新项目工作区为：`%s`", cleanPath), nil
}
