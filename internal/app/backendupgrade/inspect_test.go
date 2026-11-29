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

func TestInspectAllBackendsAndStrategies(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses unix shell script fixtures")
	}

	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeFakeCLIScript(t, filepath.Join(binDir, "claude"), "2.1.287 (Claude Code)")
	writeFakeCLIScript(t, filepath.Join(binDir, "opencode"), "1.18.15")
	writeFakeCLIScript(t, filepath.Join(binDir, "agy"), "1.5.19")
	writeFakeCLIScript(t, filepath.Join(binDir, "codex"), "codex-cli 0.169.1")

	defer config.SetUserShellEnvLookupForTest(func(env []string, key string) (string, error) {
		return binDir, nil
	})()
	env := []string{"HOME=" + root, "PATH=" + binDir}

	for _, tc := range []struct {
		backend      Backend
		wantVer      string
		wantStrategy UpgradeStrategy
		wantCmd      string
	}{
		{BackendCodex, "0.169.1", StrategyCLISelfUpdate, "codex update"},
		{BackendClaude, "2.1.287", StrategyCLISelfUpdate, "claude update"},
		{BackendOpenCode, "1.18.15", StrategyCLISelfUpdate, "opencode upgrade"},
		{BackendAntigravity, "1.5.19", StrategyCLISelfUpdate, "agy update"},
	} {
		ins := Inspect(context.Background(), InspectOptions{Backend: tc.backend, Env: env})
		if !ins.Upgradeable {
			t.Fatalf("%s expected upgradeable=true, got problem=%q (%#v)", tc.backend, ins.Problem, ins)
		}
		if ins.Strategy != tc.wantStrategy || ins.CurrentVersion != tc.wantVer || ins.CommandSummary != tc.wantCmd {
			t.Fatalf("%s got (%s, %q, %q), want (%s, %q, %q)", tc.backend, ins.Strategy, ins.CurrentVersion, ins.CommandSummary, tc.wantStrategy, tc.wantVer, tc.wantCmd)
		}
	}
}

func TestInspectCodexDetectsNPMGlobalStrategyAndPackageRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses unix shell script fixtures")
	}

	root := t.TempDir()
	pkgRoot := filepath.Join(root, "node", "lib", "node_modules", "@openai", "codex")
	pkgBin := filepath.Join(pkgRoot, "bin", "codex.js")
	prefixBin := filepath.Join(root, "node", "bin")
	if err := os.MkdirAll(filepath.Dir(pkgBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(prefixBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgRoot, "package.json"), []byte(`{"name":"@openai/codex","version":"0.169.1","bin":{"codex":"bin/codex.js"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFakeCLIScript(t, pkgBin, "codex-cli 0.169.1")
	if err := os.Symlink(pkgBin, filepath.Join(prefixBin, "codex")); err != nil {
		t.Fatal(err)
	}
	writeFakeNPMScript(t, filepath.Join(prefixBin, "npm"), filepath.Join(root, "node"), filepath.Join(root, "node", "lib", "node_modules"))

	defer config.SetUserShellEnvLookupForTest(func(env []string, key string) (string, error) {
		return prefixBin, nil
	})()
	env := []string{"HOME=" + root, "PATH=" + prefixBin}

	ins := Inspect(context.Background(), InspectOptions{Backend: BackendCodex, Env: env})
	if ins.Strategy != StrategyNPMGlobal || !ins.Upgradeable {
		t.Fatalf("expected npm_global upgradeable, got %#v", ins)
	}
	if ins.PackageRoot != pkgRoot || ins.CurrentVersion != "0.169.1" {
		t.Fatalf("unexpected codex npm inspect result: %#v", ins)
	}
}

func writeFakeCLIScript(t *testing.T, path, versionLine string) {
	t.Helper()
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then\n  echo \"" + versionLine + "\"\n  exit 0\nfi\nexit 0\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func writeFakeNPMScript(t *testing.T, path, prefix, npmRoot string) {
	t.Helper()
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"config\" ] && [ \"$2\" = \"get\" ]; then\n  echo \"" + strings.ReplaceAll(prefix, `"`, `\"`) + "\"\n  exit 0\nfi\n" +
		"if [ \"$1\" = \"root\" ] && [ \"$2\" = \"-g\" ]; then\n  echo \"" + strings.ReplaceAll(npmRoot, `"`, `\"`) + "\"\n  exit 0\nfi\n" +
		"exit 0\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestInspectVersionParsingSemverAndUnsupportedGuards(t *testing.T) {
	if got := parseVersionOutput("\x1b[33mNotice: update available\x1b[0m\nopencode (cli) v1.18.15\n"); got != "1.18.15" {
		t.Fatalf("parseVersionOutput = %q, want 1.18.15", got)
	}
	if got := parseVersionOutput("unexpected fatal banner without version"); got != "" {
		t.Fatalf("parseVersionOutput unexpected non-empty = %q", got)
	}
	if isNewerSemver("0.169.1", "0.170.0") {
		t.Fatal("expected current 0.170.0 not to report update to 0.169.1")
	}
	if !isNewerSemver("0.170.0", "0.170.0-alpha.1") {
		t.Fatal("expected release 0.170.0 to be newer than prerelease 0.170.0-alpha.1")
	}

	if runtime.GOOS == "windows" {
		t.Skip("uses unix shell script fixtures")
	}
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Codex without `update` support (exits 2 on `codex update --help`).
	codexScript := filepath.Join(binDir, "codex")
	if err := os.WriteFile(codexScript, []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'codex-cli 0.169.1'; exit 0; fi\necho \"unrecognized subcommand 'update'\" >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Broken --version on claude.
	claudeScript := filepath.Join(binDir, "claude")
	if err := os.WriteFile(claudeScript, []byte("#!/bin/sh\necho 'broken binary' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	defer config.SetUserShellEnvLookupForTest(func([]string, string) (string, error) {
		return binDir, nil
	})()
	env := []string{"HOME=" + root, "PATH=" + binDir}

	codexIns := Inspect(context.Background(), InspectOptions{Backend: BackendCodex, Env: env})
	if codexIns.Upgradeable || codexIns.Strategy != StrategyUnsupported {
		t.Fatalf("expected non-npm codex without update subcommand to be unsupported, got %#v", codexIns)
	}
	claudeIns := Inspect(context.Background(), InspectOptions{Backend: BackendClaude, Env: env})
	if claudeIns.Upgradeable || claudeIns.Problem == "" {
		t.Fatalf("expected broken --version claude to be non-upgradeable, got %#v", claudeIns)
	}
}
