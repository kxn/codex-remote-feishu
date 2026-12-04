package daemon

import (
	"context"
	"errors"
	"fmt"
	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLocalGitBindingFinishesPublicationAfterCallerCancels(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX pre-push hook to control the commit window")
	}
	ctx := context.Background()
	app, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "local-publish-node", nil)
	project, err := tr.Store.CreateProject(ctx, team.Project{Name: "Local publication", ChatID: "local-publish-chat"})
	if err != nil {
		t.Fatal(err)
	}
	first := sourceLockTestRepo(t, "local-first")
	second := sourceLockTestRepo(t, "local-second")
	if _, _, err := app.bindProjectWorkspace(ctx, project.ID, first); err != nil {
		t.Fatal(err)
	}
	secondSHA := runTestGitLocal(t, second, "rev-parse", "HEAD")
	markers := t.TempDir()
	ready, release := filepath.Join(markers, "ready"), filepath.Join(markers, "release")
	defer os.WriteFile(release, []byte("release"), 0o600)
	hook := fmt.Sprintf("#!/bin/sh\nprintf ready > %q\nwhile [ ! -f %q ]; do sleep 0.01; done\n", ready, release)
	if err := os.WriteFile(filepath.Join(second, ".git", "hooks", "pre-push"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	callerCtx, cancelCaller := context.WithCancel(ctx)
	defer cancelCaller()
	done := make(chan error, 1)
	go func() { _, _, err := app.bindProjectWorkspace(callerCtx, project.ID, second); done <- err }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("local publication never entered the pre-push commit window")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancelCaller()
	if err := os.WriteFile(release, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("publication started before cancellation must finish its binding commit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bounded publication did not finish")
	}
	saved, err := tr.Store.GetProject(ctx, project.ID)
	if err != nil || saved.WorkspaceRoot != second {
		t.Fatalf("canceled client left the old DB source: %+v err=%v", saved, err)
	}
	if actual := runTestGitLocal(t, saved.GitRelayBareDir, "rev-parse", "refs/team/base"); actual != secondSHA {
		t.Fatalf("source binding and active base diverged: %s want %s", actual, secondSHA)
	}
	// A cancellation before the commit window must publish nothing.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	unlock := app.lockProjectWorkspaceSource(project.ID)
	_, _, err = app.publishGitWorkspaceBinding(canceledCtx, project.ID, team.ProjectWorkspaceBinding{WorkspaceRoot: first, PrimaryWorkspaceNodeID: team.LocalNodeID, WorkspaceKind: "git", GitRelayBareDir: saved.GitRelayBareDir}, first, "HEAD")
	unlock()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-publication cancellation was ignored: %v", err)
	}
	if actual := runTestGitLocal(t, saved.GitRelayBareDir, "rev-parse", "refs/team/base"); actual != secondSHA {
		t.Fatal("already-canceled publication touched the active base")
	}
}

func TestCanceledRemoteGitBootstrapCannotOverwriteNewBinding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX Git startup shim to control RPC timing")
	}
	ctx := context.Background()
	app, tr, _, _, _ := setupRemoteE2EHubAndNode(t, "audit-source-node", nil)
	project, err := tr.Store.CreateProject(ctx, team.Project{Name: "Canceled source audit", ChatID: "audit-source-chat"})
	if err != nil {
		t.Fatal(err)
	}
	sourceA := sourceLockTestRepo(t, "audit-a")
	sourceB := sourceLockTestRepo(t, "audit-b")
	shaA := runTestGitLocal(t, sourceA, "rev-parse", "HEAD")
	shaB := runTestGitLocal(t, sourceB, "rev-parse", "HEAD")
	signals := t.TempDir()
	ready, release := filepath.Join(signals, "ready"), filepath.Join(signals, "release")
	finished := filepath.Join(signals, "finished")
	defer os.WriteFile(release, []byte("release"), 0600)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shimDir := t.TempDir()
	shim := fmt.Sprintf("#!/bin/sh\nif [ \"$PWD\" = %q ] && [ \"$1\" = rev-parse ] && [ \"$2\" = --is-inside-work-tree ]; then\n  printf ready > %q\n  while [ ! -f %q ]; do sleep 0.01; done\nfi\nif [ \"$1\" = -C ] && [ \"$2\" = %q ]; then\n  %q \"$@\"\n  audit_git_status=$?\n  printf finished > %q\n  exit $audit_git_status\nfi\nexec %q \"$@\"\n", sourceA, ready, release, sourceA, realGit, finished, realGit)
	if err := os.WriteFile(filepath.Join(shimDir, "git"), []byte(shim), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	firstCtx, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()
	firstDone := make(chan error, 1)
	go func() {
		_, _, err := app.bindProjectWorkspace(firstCtx, project.ID, "audit-source-node:"+sourceA)
		firstDone <- err
	}()
	deadline := time.Now().Add(6 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("remote bootstrap never entered local Git preflight")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancelFirst()
	select {
	case err := <-firstDone:
		if err == nil || !strings.Contains(err.Error(), "context canceled") {
			t.Fatalf("expected canceled Hub bind, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled Hub bind did not return")
	}
	bound, _, err := app.bindProjectWorkspace(ctx, project.ID, sourceB)
	if err != nil {
		t.Fatal(err)
	}
	bare := bound.GitRelayBareDir
	if got := runTestGitLocal(t, bare, "rev-parse", "refs/team/base"); got != shaB {
		t.Fatalf("new B base not committed: %s", got)
	}
	if err := os.WriteFile(release, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(6 * time.Second)
	for {
		if _, err := os.Stat(finished); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("canceled Node RPC did not finish its late push attempt")
		}
		time.Sleep(10 * time.Millisecond)
	}
	finalBase := runTestGitLocal(t, bare, "rev-parse", "refs/team/base")
	saved, err := tr.Store.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.WorkspaceRoot != sourceB || finalBase != shaB {
		t.Fatalf("late canceled bootstrap replaced new source: db=%s base=%s want dbB=%s baseB=%s", saved.WorkspaceRoot, finalBase, sourceB, shaB)
	}
	if got := runTestGitLocal(t, sourceA, "rev-parse", "HEAD"); got != shaA {
		t.Fatal("canceled source A was modified")
	}
	if !app.activeNodeHub().Registry().IsOnline("audit-source-node") {
		t.Fatal("audit must leave WS connected; this is single-RPC cancellation")
	}
	t.Log("late canceled RPC affected only its private staging; active source and DB remain B")
}
