package team

import (
	"context"
	"testing"
)

func TestRejectedPreparedTaskSessionStaysClearedAndFencesNewContext(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	project, _, role := seedTestProject(t, store)
	task, _, err := store.DelegateTask(ctx, DelegateTaskRequest{ProjectID: project.ID, Title: "migration", OwnerRoleID: role.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ current, request, owner, want string }{
		{"old-cwd", "old-cwd", role.ID, ""},
		{"new-context", "old-cwd", role.ID, "new-context"},
		{"other-owner-context", "other-owner-context", "other-role", "other-owner-context"},
	} {
		if err := store.UpdateTaskSession(ctx, task.ID, tc.current); err != nil {
			t.Fatal(err)
		}
		if err := store.ClearPreparedTaskSession(ctx, project.ID, task.ID, tc.owner, tc.request); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetTask(ctx, task.ID)
		if err != nil || got.NativeSessionID != tc.want {
			t.Fatalf("current=%q request=%q owner=%q got=%q want=%q err=%v", tc.current, tc.request, tc.owner, got.NativeSessionID, tc.want, err)
		}
	}
}

func TestRejectedPreparedMemberSessionStaysClearedAndFencesNewContext(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	project, _, role := seedTestProject(t, store)
	for _, tc := range []struct{ current, request, want string }{
		{"old-cwd", "old-cwd", ""},
		{"new-context", "old-cwd", "new-context"},
	} {
		if err := store.UpdateMemberSessionAndWorktree(ctx, project.ID, role.ID, tc.current, "/tmp/ws"); err != nil {
			t.Fatal(err)
		}
		if err := store.ClearPreparedMemberSession(ctx, project.ID, role.ID, tc.request); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetProjectMember(ctx, project.ID, role.ID)
		if err != nil || got.NativeSessionID != tc.want {
			t.Fatalf("current=%q request=%q got=%q want=%q err=%v", tc.current, tc.request, got.NativeSessionID, tc.want, err)
		}
	}
}
