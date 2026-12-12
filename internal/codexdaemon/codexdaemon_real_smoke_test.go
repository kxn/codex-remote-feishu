package codexdaemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func TestRealCodexLiveSmoke(t *testing.T) {
	if os.Getenv("CODEX_LIVE_SMOKE") != "1" {
		t.Skip("set CODEX_LIVE_SMOKE=1 to run isolated real codex app-server smoke test")
	}
	if runtime.GOOS == "windows" {
		t.Skip("unix socket listen smoke test runs on POSIX platforms")
	}

	codexBin, err := exec.LookPath("codex")
	if err != nil {
		t.Skipf("codex CLI not found in PATH: %v", err)
	}

	tmpDir := t.TempDir()
	_ = os.Chmod(tmpDir, 0o700)
	codexHome := filepath.Join(tmpDir, "codex-home")
	sockDir := filepath.Join(tmpDir, "sock")
	workDir := filepath.Join(tmpDir, "work")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(sockDir, "daemon.sock")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	env := append(os.Environ(),
		"CODEX_HOME="+codexHome,
		"CODEX_REMOTE_CODEX_LIVE_SOCK="+sockPath,
	)
	cmd := execlaunch.CommandContextWithEnv(ctx, codexBin, env, "app-server", "--listen", "unix://"+sockPath)
	cmd.Dir = workDir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start codex app-server failed: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	info := DaemonInfo{
		Running:    true,
		SocketPath: sockPath,
		BinaryPath: codexBin,
	}

	var clientA *Conn
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := Dial(ctx, info, env)
		if dialErr == nil {
			clientA = conn
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if clientA == nil {
		t.Fatalf("failed to dial isolated app-server socket %s (stderr: %s)", sockPath, strings.TrimSpace(stderr.String()))
	}
	defer func() { _ = clientA.Close() }()

	if err := clientA.Initialize(ctx, "smoke-client-a", "0.1.0"); err != nil {
		t.Fatalf("clientA Initialize failed: %v", err)
	}

	startRaw, err := clientA.Call(ctx, "thread/start", map[string]any{
		"cwd": workDir,
	})
	if err != nil {
		t.Fatalf("thread/start failed: %v (stderr: %s)", err, strings.TrimSpace(stderr.String()))
	}
	var startResp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(startRaw, &startResp); err != nil || strings.TrimSpace(startResp.Thread.ID) == "" {
		t.Fatalf("unexpected thread/start payload %s: %v", string(startRaw), err)
	}
	threadID := strings.TrimSpace(startResp.Thread.ID)

	t.Setenv(SocketOverrideEnv, sockPath)
	catalog := NewLiveCatalog(func() (string, []string) {
		return codexBin, env
	}, nil, nil)

	recent, err := catalog.RecentThreads(20)
	if err != nil {
		t.Fatalf("LiveCatalog.RecentThreads failed: %v", err)
	}
	var foundLoaded bool
	for _, item := range recent {
		if item.ThreadID == threadID {
			foundLoaded = item.Loaded
		}
	}
	if !foundLoaded {
		t.Fatalf("expected thread %s in LiveCatalog with Loaded=true, got %+v", threadID, recent)
	}

	clientB, err := Dial(ctx, info, env)
	if err != nil {
		t.Fatalf("clientB Dial failed: %v", err)
	}
	defer func() { _ = clientB.Close() }()

	if err := clientB.Initialize(ctx, "smoke-client-b", "0.1.0"); err != nil {
		t.Fatalf("clientB Initialize failed: %v", err)
	}
	readRaw, err := clientB.Call(ctx, "thread/read", map[string]any{
		"threadId":     threadID,
		"includeTurns": false,
	})
	if err != nil {
		t.Fatalf("clientB thread/read failed: %v", err)
	}
	if !strings.Contains(string(readRaw), threadID) {
		t.Fatalf("expected threadID %s in clientB thread/read response: %s", threadID, string(readRaw))
	}

	// On 0-turn threads without persisted rollout yet, thread/resume may return "no rollout found";
	// if it succeeds, also exercise thread/unsubscribe and confirm clientA still sees the loaded thread.
	if _, resumeErr := clientB.Call(ctx, "thread/resume", map[string]any{
		"threadId": threadID,
	}); resumeErr == nil {
		if _, unsubErr := clientB.Call(ctx, "thread/unsubscribe", map[string]any{
			"threadId": threadID,
		}); unsubErr != nil {
			t.Fatalf("clientB thread/unsubscribe failed: %v", unsubErr)
		}
	}

	loadedRaw, err := clientA.Call(ctx, "thread/loaded/list", map[string]any{"limit": 20})
	if err != nil {
		t.Fatalf("clientA thread/loaded/list failed: %v", err)
	}
	if !strings.Contains(string(loadedRaw), threadID) {
		t.Fatalf("expected threadID %s still loaded for clientA, got %s", threadID, string(loadedRaw))
	}
}
