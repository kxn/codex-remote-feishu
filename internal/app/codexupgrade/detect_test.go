package codexupgrade

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/kxn/codex-remote-feishu/internal/config"
)

func TestSamePathUsesPlatformCanonicalComparison(t *testing.T) {
	if !samePath(`\\?\C:\Users\Codex\bin\codex.exe`, `c:/users/codex/bin/codex.exe`) {
		t.Fatal("expected samePath to use platform canonical comparison after symlink resolution")
	}
}

func TestInspectTreatsBundleConfigWithPATHCodexAsStandaloneNPM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses unix shell scripts")
	}

	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	defer config.SetUserShellEnvLookupForTest(func([]string, string) (string, error) {
		return "", os.ErrNotExist
	})()
	packageRoot := filepath.Join(root, "node", "lib", "node_modules", "@openai", "codex")
	packageBin := filepath.Join(packageRoot, "bin", "codex.js")
	if err := os.MkdirAll(filepath.Dir(packageBin), 0o755); err != nil {
		t.Fatalf("MkdirAll package bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(packageRoot, "package.json"), []byte("{\"name\":\"@openai/codex\",\"version\":\"0.124.0\",\"bin\":{\"codex\":\"bin/codex.js\"}}\n"), 0o644); err != nil {
		t.Fatalf("WriteFile package.json: %v", err)
	}
	if err := os.WriteFile(packageBin, []byte("#!/usr/bin/env node\n"), 0o755); err != nil {
		t.Fatalf("WriteFile package bin: %v", err)
	}

	prefixBin := filepath.Join(root, "node", "bin")
	if err := os.MkdirAll(prefixBin, 0o755); err != nil {
		t.Fatalf("MkdirAll prefix bin: %v", err)
	}
	if err := os.Symlink(packageBin, filepath.Join(prefixBin, "codex")); err != nil {
		t.Fatalf("Symlink codex: %v", err)
	}

	fakeBin := filepath.Join(root, "fake-bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatalf("MkdirAll fake bin: %v", err)
	}
	npmScript := "#!/bin/sh\n" +
		"if [ \"$1\" = \"config\" ] && [ \"$2\" = \"get\" ] && [ \"$3\" = \"prefix\" ]; then\n" +
		"  printf '%s\\n' \"" + filepath.Join(root, "node") + "\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"root\" ] && [ \"$2\" = \"-g\" ]; then\n" +
		"  printf '%s\\n' \"" + filepath.Join(root, "node", "lib", "node_modules") + "\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "npm"), []byte(npmScript), 0o755); err != nil {
		t.Fatalf("WriteFile npm: %v", err)
	}

	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+prefixBin)
	bundlePath := filepath.Join(root, ".vscode-server", "extensions", "openai.chatgpt-1", "bin", "linux-x86_64", "codex.real")
	if err := os.MkdirAll(filepath.Dir(bundlePath), 0o755); err != nil {
		t.Fatalf("MkdirAll bundle path: %v", err)
	}
	if err := os.WriteFile(bundlePath, []byte("bundle"), 0o755); err != nil {
		t.Fatalf("WriteFile bundle path: %v", err)
	}

	info := Inspect(context.Background(), InspectOptions{ConfiguredBinary: bundlePath})
	if info.SourceKind != SourceStandaloneNPM {
		t.Fatalf("SourceKind = %q, want %q (%#v)", info.SourceKind, SourceStandaloneNPM, info)
	}
	if info.PackageVersion != "0.124.0" {
		t.Fatalf("PackageVersion = %q", info.PackageVersion)
	}
	if info.EffectiveBinary != filepath.Join(prefixBin, "codex") {
		t.Fatalf("EffectiveBinary = %q, want %q", info.EffectiveBinary, filepath.Join(prefixBin, "codex"))
	}
}

func TestInspectTreatsLiveBundleBinaryAsBundleBacked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses unix bundle path")
	}

	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	defer config.SetUserShellEnvLookupForTest(func([]string, string) (string, error) {
		return "", os.ErrNotExist
	})()
	t.Setenv("PATH", root)

	bundlePath := filepath.Join(root, ".vscode-server", "extensions", "openai.chatgpt-1", "bin", "linux-x86_64", "codex.real")
	if err := os.MkdirAll(filepath.Dir(bundlePath), 0o755); err != nil {
		t.Fatalf("MkdirAll bundle path: %v", err)
	}
	if err := os.WriteFile(bundlePath, []byte("bundle"), 0o755); err != nil {
		t.Fatalf("WriteFile bundle path: %v", err)
	}

	info := Inspect(context.Background(), InspectOptions{ConfiguredBinary: bundlePath})
	if info.SourceKind != SourceVSCodeBundle {
		t.Fatalf("SourceKind = %q, want %q", info.SourceKind, SourceVSCodeBundle)
	}
}

func TestInspectPrefersSiblingNPMIgnoresStderrNoiseAndRejectsUnrelatedNPM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses unix shell scripts")
	}

	root := t.TempDir()
	defer config.SetUserShellEnvLookupForTest(func([]string, string) (string, error) {
		return "", os.ErrNotExist
	})()

	// Unrelated standalone codex in homebrew-like dir vs separate npm global installation.
	brewBin := filepath.Join(root, "brew", "bin")
	npmBin := filepath.Join(root, "node", "bin")
	pkgRoot := filepath.Join(root, "node", "lib", "node_modules", "@openai", "codex")
	for _, dir := range []string{brewBin, npmBin, filepath.Join(pkgRoot, "bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pkgRoot, "package.json"), []byte(`{"name":"@openai/codex","version":"0.169.1","bin":{"codex":"bin/codex.js"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgRoot, "bin", "codex.js"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	brewCodex := filepath.Join(brewBin, "codex")
	if err := os.WriteFile(brewCodex, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Sibling npm in brewBin vs npmBin; also emits stderr npm warning and JSON-quoted prefix.
	npmScript := func(tag string) string {
		return "#!/bin/sh\n" +
			"echo 'npm warn noisy stderr' >&2\n" +
			"if [ \"$1\" = \"config\" ] && [ \"$2\" = \"get\" ]; then\n" +
			"  printf '\"%s\"\\n' \"" + filepath.Join(root, "node") + "\"\n" +
			"  exit 0\n" +
			"fi\n" +
			"if [ \"$1\" = \"root\" ] && [ \"$2\" = \"-g\" ]; then\n" +
			"  printf '%s\\n' \"" + filepath.Join(root, "node", "lib", "node_modules") + "\"\n" +
			"  exit 0\n" +
			"fi\n" +
			"exit 1\n"
	}
	siblingNPM := filepath.Join(brewBin, "npm")
	if err := os.WriteFile(siblingNPM, []byte(npmScript("brew")), 0o755); err != nil {
		t.Fatal(err)
	}
	otherNPM := filepath.Join(npmBin, "npm")
	if err := os.WriteFile(otherNPM, []byte(npmScript("node")), 0o755); err != nil {
		t.Fatal(err)
	}

	env := []string{"HOME=" + root, "PATH=" + npmBin + string(os.PathListSeparator) + brewBin}
	info := Inspect(context.Background(), InspectOptions{
		ConfiguredBinary: brewCodex,
		Env:              env,
	})
	if info.NPMCommand != canonicalPath(siblingNPM) {
		t.Fatalf("NPMCommand = %q, want sibling %q", info.NPMCommand, siblingNPM)
	}
	if info.NPMPrefix != filepath.Join(root, "node") {
		t.Fatalf("expected JSON-unquoted stderr-clean NPMPrefix, got %q", info.NPMPrefix)
	}
	if info.SourceKind != SourceStandaloneOther {
		t.Fatalf("expected non-matching global npm not to claim brew codex: got %q (%#v)", info.SourceKind, info)
	}
}
