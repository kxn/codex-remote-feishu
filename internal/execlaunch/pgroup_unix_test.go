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
