package team

import (
	"context"
	"errors"
	"strings"
)

// A workroom is a conversation context. Only its active owner can use
// that task's execution slot. Other participants must get a separate wake,
// even when they happen to have exactly one unrelated task running.
func resolveMessageDelivery(ctx context.Context, store *Store, projectID, roleID, topicTaskID string) (taskID string, canSteer bool) {
	taskID = resolveInboxTaskBinding(ctx, store, projectID, roleID, topicTaskID)
	return taskID, strings.TrimSpace(topicTaskID) == "" || taskID != ""
}

// resolveInboxTaskBinding returns candidateTaskID only when the task exists in
// projectID, is actively owned by targetRoleID, and is neither waiting_human
// nor terminal. Otherwise it returns "" so ClaimNextInbox will not silently
// drop cross-role wakes, escalations, or reminders and non-owners will not
// execute inside the owner's task-isolated session or worktree.
func resolveInboxTaskBinding(ctx context.Context, store *Store, projectID, targetRoleID, candidateTaskID string) string {
	candidateTaskID = strings.TrimSpace(candidateTaskID)
	projectID = strings.TrimSpace(projectID)
	targetRoleID = strings.TrimSpace(targetRoleID)
	if candidateTaskID == "" || store == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t, err := store.GetTask(ctx, candidateTaskID)
	if err != nil {
		return ""
	}
	if projectID != "" && t.ProjectID != projectID {
		return ""
	}
	if IsTerminalTaskStatus(t.Status) || t.Status == TaskWaitingHuman || t.Status == TaskFailed {
		return ""
	}
	if targetRoleID == "" || strings.TrimSpace(t.OwnerRoleID) != targetRoleID {
		return ""
	}
	return t.ID
}

// resolveOptionalParentTaskID resolves a user/agent-supplied parent task ref
// (such as "#6" or a task ID) into its canonical task ID, returning "" when blank
// or unresolved so parent_task_id never stores unjoined display shorthands.
func resolveOptionalParentTaskID(ctx context.Context, store *Store, projectID, rawParent string) string {
	rawParent = strings.TrimSpace(rawParent)
	projectID = strings.TrimSpace(projectID)
	if rawParent == "" || store == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t, err := store.GetTaskByRef(ctx, projectID, rawParent)
	if err != nil || (projectID != "" && t.ProjectID != projectID) {
		return ""
	}
	return t.ID
}

// resolveOptionalBaseRef normalizes an optional worktree base ref; if rawBase starts with `#`,
// it resolves that referenced task's git branch inside projectID.
func resolveOptionalBaseRef(ctx context.Context, store *Store, projectID, rawBase string) (string, error) {
	trimmed := strings.TrimSpace(rawBase)
	if trimmed == "" || !strings.HasPrefix(trimmed, "#") {
		return trimmed, nil
	}
	if store == nil {
		return "", ErrInvalidArgument
	}
	t, err := store.GetTaskByRef(ctx, strings.TrimSpace(projectID), trimmed)
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(t.GitBranch)
	if branch == "" {
		return "", ErrInvalidArgument
	}
	return branch, nil
}

func enrollProjectMemberIfMissing(ctx context.Context, store *Store, projectID, gatewayID string) {
	if store == nil || strings.TrimSpace(projectID) == "" || strings.TrimSpace(gatewayID) == "" {
		return
	}
	role, roleErr := store.GetRoleByGatewayID(ctx, gatewayID)
	if roleErr != nil {
		return
	}
	mem, memErr := store.GetProjectMember(ctx, projectID, role.ID)
	if errors.Is(memErr, ErrNotFound) || (memErr == nil && mem.Status == MemberRemoved) {
		_, _ = store.UpsertProjectMember(ctx, ProjectMember{
			ProjectID: projectID,
			RoleID:    role.ID,
			Status:    MemberActive,
		})
	}
}
