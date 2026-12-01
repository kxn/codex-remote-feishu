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

	// Also verify DeepSeek Harness npm global detection
	dshPkgRoot := filepath.Join(root, "node", "lib", "node_modules", "@deepseek-ai", "dsh")
	dshPkgBin := filepath.Join(dshPkgRoot, "lib", "bin.js")
	if err := os.MkdirAll(filepath.Dir(dshPkgBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dshPkgRoot, "package.json"), []byte(`{"name":"@deepseek-ai/dsh","version":"0.2.2-rc.5","bin":{"dsh":"lib/bin.js"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFakeCLIScript(t, dshPkgBin, "0.2.2-rc.5")
	if err := os.Symlink(dshPkgBin, filepath.Join(prefixBin, "dsh")); err != nil {
		t.Fatal(err)
	}
	dshIns := Inspect(context.Background(), InspectOptions{Backend: BackendDeepSeek, Env: env})
	if dshIns.Strategy != StrategyNPMGlobal || !dshIns.Upgradeable || dshIns.PackageName != "@deepseek-ai/dsh" {
		t.Fatalf("expected npm_global upgradeable for dsh, got %#v", dshIns)
	}
	if dshIns.CurrentVersion != "0.2.2-rc.5" || !strings.Contains(dshIns.CommandSummary, "@deepseek-ai/dsh") {
		t.Fatalf("unexpected dsh inspect result: %#v", dshIns)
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

func TestInspectHomebrewAppBundleAndUnicodePackageRoot(t *testing.T) {
	t.Parallel()

	// Regression: segment-wise lookup handles multi-byte case-expanding runes before /node_modules/.
	gotRoot := inferNodePackageRoot("/Users/demo/İbrahim/npm/node_modules/@openai/codex/bin/codex.js")
	wantRoot := filepath.FromSlash("/Users/demo/İbrahim/npm/node_modules/@openai/codex")
	if gotRoot != wantRoot {
		t.Fatalf("inferNodePackageRoot = %q, want %q", gotRoot, wantRoot)
	}

	if runtime.GOOS == "windows" {
		t.Skip("uses unix shell script fixtures")
	}
	root := t.TempDir()
	cellarOpenCode := filepath.Join(root, "opt", "homebrew", "Cellar", "opencode", "1.18.15", "bin", "opencode")
	if err := os.MkdirAll(filepath.Dir(cellarOpenCode), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFakeCLIScript(t, cellarOpenCode, "1.18.15")

	appBundleAgy := filepath.Join(root, "Applications", "Antigravity.app", "Contents", "Resources", "app", "bin", "agy")
	if err := os.MkdirAll(filepath.Dir(appBundleAgy), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFakeCLIScript(t, appBundleAgy, "1.5.19")

	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	unsupportedAgy := filepath.Join(binDir, "agy")
	if err := os.WriteFile(unsupportedAgy, []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo '1.5.19'; exit 0; fi\necho 'unknown subcommand' >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := []string{"HOME=" + root, "PATH=" + binDir}
	brewIns := Inspect(context.Background(), InspectOptions{Backend: BackendOpenCode, ConfiguredBinary: cellarOpenCode, Env: env})
	if brewIns.Upgradeable || brewIns.Strategy != StrategyUnsupported || brewIns.CommandSummary != "brew upgrade opencode" {
		t.Fatalf("expected Homebrew formula opencode to report brew upgrade guidance, got %#v", brewIns)
	}

	appIns := Inspect(context.Background(), InspectOptions{Backend: BackendAntigravity, ConfiguredBinary: appBundleAgy, Env: env})
	if appIns.Upgradeable || appIns.Strategy != StrategyUnsupported || !strings.Contains(appIns.CommandSummary, "brew upgrade --cask antigravity") {
		t.Fatalf("expected .app bundle agy to be unsupported, got %#v", appIns)
	}

	cliIns := Inspect(context.Background(), InspectOptions{Backend: BackendAntigravity, Env: env})
	if cliIns.Upgradeable || cliIns.Strategy != StrategyUnsupported {
		t.Fatalf("expected unsupported `agy update --help` to disable CLI self-update, got %#v", cliIns)
	}
}
