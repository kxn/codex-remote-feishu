package backendupgrade

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
)

func TestRunUpgradeSelfUpdateRefreshesVersionAndCapturesOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses unix shell script fixtures")
	}

	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	stateFile := filepath.Join(root, "version.txt")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateFile, []byte("2.1.100 (Claude Code)"), 0o644); err != nil {
		t.Fatal(err)
	}
	claudePath := filepath.Join(binDir, "claude")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then\n" +
		"  cat \"" + stateFile + "\"\n" +
		"  echo \"\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"update\" ]; then\n" +
		"  printf '2.1.287 (Claude Code)' > \"" + stateFile + "\"\n" +
		"  echo 'Updated Claude Code to 2.1.287'\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(claudePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	defer config.SetUserShellEnvLookupForTest(func(env []string, key string) (string, error) {
		return binDir + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin", nil
	})()
	env := []string{"HOME=" + root, "PATH=" + binDir + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin"}

	ins := Inspect(context.Background(), InspectOptions{Backend: BackendClaude, Env: env})
	if ins.CurrentVersion != "2.1.100" {
		t.Fatalf("before version = %q, want 2.1.100", ins.CurrentVersion)
	}
	res, err := RunUpgrade(context.Background(), ins, "", env, "")
	if err != nil {
		t.Fatalf("RunUpgrade: %v", err)
	}
	if res.BeforeVersion != "2.1.100" || res.AfterVersion != "2.1.287" || !res.Changed {
		t.Fatalf("unexpected RunUpgrade result: %#v", res)
	}
	if !strings.Contains(res.OutputTail, "Updated Claude Code to 2.1.287") {
		t.Fatalf("OutputTail missing upgrade log: %q", res.OutputTail)
	}
}

func TestRunUpgradeCapturesFailureTail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses unix shell script fixtures")
	}

	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	opencodePath := filepath.Join(binDir, "opencode")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then echo '1.18.0'; exit 0; fi\n" +
		"echo 'network timeout downloading release' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(opencodePath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	defer config.SetUserShellEnvLookupForTest(func(env []string, key string) (string, error) {
		return binDir + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin", nil
	})()
	env := []string{"HOME=" + root, "PATH=" + binDir + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin"}

	ins := Inspect(context.Background(), InspectOptions{Backend: BackendOpenCode, Env: env})
	res, err := RunUpgrade(context.Background(), ins, "", env, "")
	if err == nil {
		t.Fatal("expected RunUpgrade failure")
	}
	if !strings.Contains(res.OutputTail, "network timeout downloading release") {
		t.Fatalf("expected stderr captured in OutputTail, got %q", res.OutputTail)
	}
}
