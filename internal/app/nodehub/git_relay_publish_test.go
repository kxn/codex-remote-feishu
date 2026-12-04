package nodehub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func publishTestSource(t *testing.T, name string) (string, string) {
	t.Helper()
	repo := filepath.Join(t.TempDir(), name)
	runTestGit(t, "", "init", repo)
	if err := os.WriteFile(filepath.Join(repo, name+".txt"), []byte(name), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "-c", "user.name=PublishTest", "-c", "user.email=publish@example.com", "commit", "-m", name)
	return repo, runTestGit(t, repo, "rev-parse", "HEAD")
}

func TestFixedRefPublicationRollsBackOnBindingFailureWithoutChangingOldRefs(t *testing.T) {
	ctx := context.Background()
	relay := NewGitRelay(t.TempDir(), false)
	active, err := relay.EnsureBareRepo(ctx, "active")
	if err != nil {
		t.Fatal(err)
	}
	first, firstSHA := publishTestSource(t, "old-source")
	second, secondSHA := publishTestSource(t, "new-source")
	if _, err := relay.SeedLocalRepoToRelay(ctx, first, active); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, active, "update-ref", "refs/team/old-role", firstSHA)
	stagingID, stage, cleanup, err := relay.NewSourceStagingRepo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	// Staging HEAD is deliberately unborn: publication must use its explicit ref.
	runTestGit(t, second, "push", stage, "HEAD:refs/team/base")
	sentinel := errors.New("binding transaction failed")
	_, err = relay.PublishRepoRefToRelay(ctx, stage, "refs/team/base", active, func(sha string) error {
		if sha != secondSHA {
			t.Fatalf("published a mutable/wrong source ref: got %s want %s", sha, secondSHA)
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("missing binding failure: %v", err)
	}
	if got := runTestGit(t, active, "rev-parse", "refs/team/base"); got != firstSHA {
		t.Fatalf("failed binding left active base changed: %s", got)
	}
	if got := runTestGit(t, active, "rev-parse", "refs/team/old-role"); got != firstSHA {
		t.Fatalf("failed binding archived/removed an existing role ref: %s", got)
	}
	if got, err := relay.PublishRepoRefToRelay(ctx, stage, "refs/team/base", active, func(string) error { return nil }); err != nil || got != secondSHA {
		t.Fatalf("normal publication did not recover: sha=%s err=%v", got, err)
	}
	if got := runTestGit(t, active, "rev-parse", "refs/team/archive/"+firstSHA+"/old-role"); got != firstSHA {
		t.Fatalf("old source's published role work was lost: %s", got)
	}
	cleanup()
	deadline := time.Now().Add(time.Second)
	for {
		if _, err := os.Stat(stage); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("staging was not cleaned")
		}
		time.Sleep(time.Millisecond)
	}
	if got := runTestGit(t, active, "rev-parse", "refs/team/base"); got != secondSHA {
		t.Fatalf("staging cleanup touched the active repository: %s", got)
	}
	request := httptest.NewRequest(http.MethodGet, GitRelayPrefix+SanitizeProjectRepoName(stagingID)+".git/info/refs?service=git-receive-pack", nil)
	response := httptest.NewRecorder()
	relay.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("late legacy bootstrap should see 404 after staging cleanup: code=%d", response.Code)
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("late HTTP request recreated retired staging: %v", err)
	}
}

func TestReconciliationFailureReportsPublishedSourceAndKeepsOldWork(t *testing.T) {
	ctx := context.Background()
	relay := NewGitRelay(t.TempDir(), false)
	active, err := relay.EnsureBareRepo(ctx, "active")
	if err != nil {
		t.Fatal(err)
	}
	first, firstSHA := publishTestSource(t, "first")
	second, secondSHA := publishTestSource(t, "second")
	if _, err := relay.SeedLocalRepoToRelay(ctx, first, active); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, active, "update-ref", "refs/team/old-role", firstSHA)
	// A pre-existing ref blocks the archive namespace, forcing reconciliation to fail.
	runTestGit(t, active, "update-ref", "refs/team/archive/"+firstSHA, firstSHA)
	committed := false
	sha, err := relay.PublishRepoRefToRelay(ctx, second, "HEAD", active, func(string) error { committed = true; return nil })
	if !committed || !errors.Is(err, ErrSourceReconciliationPending) || sha != secondSHA {
		t.Fatalf("committed publication was mislabeled as unexecuted: committed=%v sha=%s err=%v", committed, sha, err)
	}
	if got := runTestGit(t, active, "rev-parse", "refs/team/base"); got != secondSHA {
		t.Fatal("published source and committed binding diverged")
	}
	if got := runTestGit(t, active, "rev-parse", "refs/team/old-role"); got != firstSHA {
		t.Fatal("old published work was lost on reconciliation failure")
	}
}
