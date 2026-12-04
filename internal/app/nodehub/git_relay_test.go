package nodehub

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/team"
	"github.com/kxn/codex-remote-feishu/internal/config"
)

func runTestGit(t *testing.T, workDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if workDir != "" {
		cmd.Dir = workDir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, workDir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestGitRelayAuthRefGuardAndZeroSecretConfig(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmp := t.TempDir()
	store, err := team.OpenStore(filepath.Join(tmp, "team.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	cfg := config.NodeHubSettings{
		Enabled:      true,
		BindHost:     "127.0.0.1",
		Port:         0,
		AllowedCIDRs: []string{"127.0.0.1/32"},
	}
	srv, err := NewServer(cfg, store, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	relay := NewGitRelay(filepath.Join(tmp, "git-relay"), false)
	srv.AttachGitRelay(relay)
	// Calling AttachGitRelay a second time must be idempotent (no ServeMux panic).
	srv.AttachGitRelay(relay)

	if err := srv.Bind(); err != nil {
		t.Fatalf("srv.Bind: %v", err)
	}
	go func() { _ = srv.Serve(ctx) }()
	defer func() { _ = srv.Shutdown(context.Background()) }()

	nodeID := "node-git-test"
	secret := "super-secret-node-token"
	if _, err := store.UpsertNode(ctx, team.NodeRecord{
		ID:         nodeID,
		Hostname:   "host-a",
		SecretHash: HashNodeSecret(secret),
		Status:     team.NodeOnline,
	}); err != nil {
		t.Fatalf("UpsertNode: %v", err)
	}

	if _, err := relay.EnsureBareRepo(ctx, "proj-relay-1"); err != nil {
		t.Fatalf("EnsureBareRepo: %v", err)
	}

	// Build source repo A and push to refs/team/base via zero-leak extraHeader.
	srcRepo := filepath.Join(tmp, "src-repo")
	runTestGit(t, "", "init", srcRepo)
	runTestGit(t, srcRepo, "config", "user.email", "a@example.com")
	runTestGit(t, srcRepo, "config", "user.name", "NodeA")
	if err := os.WriteFile(filepath.Join(srcRepo, "README.md"), []byte("hello relay\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, srcRepo, "add", "README.md")
	runTestGit(t, srcRepo, "commit", "-m", "initial commit")
	headSHA := runTestGit(t, srcRepo, "rev-parse", "HEAD")

	remoteURL := srv.BaseURL() + GitRelayPrefix + "proj-relay-1.git"

	// 1. Unauthenticated push must fail.
	unauthCmd := exec.Command("git", "-C", srcRepo, "push", remoteURL, "HEAD:refs/team/base")
	unauthCmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := unauthCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected unauthenticated push to fail, got ok: %s", string(out))
	}

	// 2. Authenticated push to protected branch refs/heads/main must be rejected (403).
	protCmd := exec.Command("git",
		"-c", "http.extraHeader=Authorization: Bearer "+secret,
		"-c", "http.extraHeader=X-Node-ID: "+nodeID,
		"-C", srcRepo, "push", remoteURL, "HEAD:refs/heads/main")
	protCmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := protCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected push to refs/heads/main to be rejected, got ok: %s", string(out))
	}

	// 3. Authenticated push to refs/team/base must succeed.
	runTestGit(t, srcRepo,
		"-c", "http.extraHeader=Authorization: Bearer "+secret,
		"-c", "http.extraHeader=X-Node-ID: "+nodeID,
		"push", remoteURL, "HEAD:refs/team/base")

	// 4. Node B fetches refs/team/* into mirror without writing any secret to .git/config.
	mirrorB := filepath.Join(tmp, "mirror-b.git")
	runTestGit(t, "", "init", "--bare", mirrorB)
	runTestGit(t, mirrorB,
		"-c", "http.extraHeader=Authorization: Bearer "+secret,
		"-c", "http.extraHeader=X-Node-ID: "+nodeID,
		"fetch", remoteURL, "refs/team/*:refs/team/*")
	gotSHA := runTestGit(t, mirrorB, "rev-parse", "refs/team/base")
	if gotSHA != headSHA {
		t.Fatalf("fetched SHA=%s, want %s", gotSHA, headSHA)
	}

	// Assert zero secret material in mirror or src .git/config.
	for _, cfgPath := range []string{filepath.Join(srcRepo, ".git", "config"), filepath.Join(mirrorB, "config")} {
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "Bearer") {
			t.Fatalf("secret leaked into git config %s:\n%s", cfgPath, string(raw))
		}
	}

	// 5. Corrupt gzip git-receive-pack must fail closed with 400 (never bypass ref guard).
	badReq, err := http.NewRequest(http.MethodPost, remoteURL+"/git-receive-pack", bytes.NewReader([]byte("not-valid-gzip")))
	if err != nil {
		t.Fatal(err)
	}
	badReq.Header.Set("Content-Encoding", "gzip")
	badReq.Header.Set(HeaderNodeID, nodeID)
	badReq.Header.Set(HeaderAuthorization, "Bearer "+secret)
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for corrupt gzip git-receive-pack, got %d", badResp.StatusCode)
	}

	// 6. Chunked git-receive-pack body (ContentLength = -1, >1 MiB) must be spooled so Go CGI succeeds.
	bigFile := make([]byte, 1200*1024)
	for i := range bigFile {
		bigFile[i] = byte('A' + (i % 26))
	}
	if err := os.WriteFile(filepath.Join(srcRepo, "large.bin"), bigFile, 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, srcRepo, "add", "large.bin")
	runTestGit(t, srcRepo, "commit", "-m", "large commit")
	largeSHA := runTestGit(t, srcRepo, "rev-parse", "HEAD")
	runTestGit(t, srcRepo,
		"-c", "http.postBuffer=524288",
		"-c", "http.extraHeader=Authorization: Bearer "+secret,
		"-c", "http.extraHeader=X-Node-ID: "+nodeID,
		"push", remoteURL, "HEAD:refs/team/chunked-test")
	runTestGit(t, mirrorB,
		"-c", "http.extraHeader=Authorization: Bearer "+secret,
		"-c", "http.extraHeader=X-Node-ID: "+nodeID,
		"fetch", remoteURL, "refs/team/*:refs/team/*")
	if gotLarge := runTestGit(t, mirrorB, "rev-parse", "refs/team/chunked-test"); gotLarge != largeSHA {
		t.Fatalf("expected chunked push SHA %s, got %s", largeSHA, gotLarge)
	}
	_ = time.Now()
}
