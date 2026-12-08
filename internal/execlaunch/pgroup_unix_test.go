//go:build !windows

package execlaunch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPrepareHeadlessProcessTreeKillsGrandchildrenOnCleanup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	cmd := CommandContext(context.Background(), "sh", "-c", fmt.Sprintf("sleep 30 >/dev/null 2>&1 & echo $! > %q", pidFile))
	cleanup := PrepareHeadlessProcessTree(cmd)
	if err := cmd.Run(); err != nil {
		t.Fatalf("cmd.Run: %v", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid child pid %q: %v", string(raw), err)
	}
	cleanup()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("grandchild pid %d still alive after cleanup", pid)
}

func TestPrepareHeadlessProcessTreeKillsDetachedSessionGrandchildren(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "setsid_child.pid")
	script := fmt.Sprintf(`
if command -v setsid >/dev/null 2>&1; then
  setsid sh -c 'echo $$ > %q; exec sleep 30' </dev/null >/dev/null 2>&1 &
elif command -v python3 >/dev/null 2>&1; then
  python3 -c 'import os,time; os.setsid(); open(%q,"w").write(str(os.getpid())); time.sleep(30)' </dev/null >/dev/null 2>&1 &
else
  sh -c 'echo $$ > %q; exec sleep 30' </dev/null >/dev/null 2>&1 &
fi
sleep 30
`, pidFile, pidFile, pidFile)

	ctx, cancel := context.WithCancel(context.Background())
	cmd := CommandContext(ctx, "sh", "-c", script)
	cleanup := PrepareHeadlessProcessTree(cmd)
	defer cleanup()

	if err := cmd.Start(); err != nil {
		t.Fatalf("cmd.Start: %v", err)
	}

	var pid int
	waitPIDDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitPIDDeadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if parsed, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil && parsed > 0 {
				pid = parsed
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pid <= 0 {
		cancel()
		_ = cmd.Wait()
		t.Fatal("timed out waiting for detached grandchild pid file")
	}

	cancel()
	_ = cmd.Wait()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("detached session grandchild pid %d still alive after context cancel", pid)
}

func TestPrepareHeadlessProcessTreePreservesDetachedChildWithoutMarker(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "detached_without_marker.pid")
	script := fmt.Sprintf(`
if command -v setsid >/dev/null 2>&1; then
  setsid env -u %s sh -c 'echo $$ > %q; exec sleep 30' </dev/null >/dev/null 2>&1 &
elif command -v python3 >/dev/null 2>&1; then
  python3 -c 'import os,time; os.environ.pop(%q, None); os.setsid(); open(%q,"w").write(str(os.getpid())); time.sleep(30)' </dev/null >/dev/null 2>&1 &
else
  exit 0
fi
`, HeadlessProcTreeEnvKey, pidFile, HeadlessProcTreeEnvKey, pidFile)

	cmd := CommandContext(context.Background(), "sh", "-c", script)
	cleanup := PrepareHeadlessProcessTree(cmd)
	if err := cmd.Run(); err != nil {
		cleanup()
		t.Fatalf("cmd.Run: %v", err)
	}

	var pid int
	waitPIDDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitPIDDeadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if parsed, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil && parsed > 0 {
				pid = parsed
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pid <= 0 {
		cleanup()
		t.Skip("setsid/python3 unavailable to launch detached session without marker")
	}
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})

	cleanup()

	// Confirm the detached session child (which dropped CODEX_REMOTE_PROC_TREE)
	// survives PrepareHeadlessProcessTree cleanup instead of being SIGKILLed.
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			t.Fatalf("detached child pid %d died after cleanup when %s was unset: %v", pid, HeadlessProcTreeEnvKey, err)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
