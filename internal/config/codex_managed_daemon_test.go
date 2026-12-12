package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeFakeNPMCodex(t *testing.T, rootDir, version string) string {
	t.Helper()
	pkgRoot := filepath.Join(rootDir, "lib", "node_modules", "@openai", "codex")
	binEntry := filepath.Join(pkgRoot, "bin", "codex.js")
	if err := os.MkdirAll(filepath.Dir(binEntry), 0o755); err != nil {
		t.Fatal(err)
	}
	pkgJSON := fmt.Sprintf(`{"name":"@openai/codex","version":%q,"bin":{"codex":"bin/codex.js"}}`, version)
	if err := os.WriteFile(filepath.Join(pkgRoot, "package.json"), []byte(pkgJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binEntry, []byte("#!/usr/bin/env node\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		cmdPath := filepath.Join(rootDir, "codex.cmd")
		writeExecutableFileForTest(t, cmdPath)
		return cmdPath
	}
	linkPath := filepath.Join(rootDir, "bin", "codex")
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(binEntry, linkPath); err != nil {
		t.Fatal(err)
	}
	return linkPath
}

func writeFakeManagedDaemonCodex(t *testing.T, codexHome, version string) string {
	t.Helper()
	relDir := filepath.Join(codexHome, "packages", "app-server-daemon", "releases", version+"-test")
	binName := "codex"
	entryRel := "bin/codex"
	if runtime.GOOS == "windows" {
		binName = "codex.exe"
		entryRel = "bin/codex.exe"
	}
	binPath := filepath.Join(relDir, "bin", binName)
	writeExecutableFileForTest(t, binPath)
	manifest := fmt.Sprintf(`{"layoutVersion":1,"version":%q,"entrypoint":%q}`, version, entryRel)
	if err := os.WriteFile(filepath.Join(relDir, "codex-package.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	currentLink := filepath.Join(codexHome, "packages", "app-server-daemon", "current")
	if err := os.MkdirAll(filepath.Dir(currentLink), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		// Copy into current on Windows to avoid needing symlink privilege in tests.
		curBin := filepath.Join(currentLink, "bin", binName)
		writeExecutableFileForTest(t, curBin)
		if err := os.WriteFile(filepath.Join(currentLink, "codex-package.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		return curBin
	}
	if err := os.Symlink(relDir, currentLink); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(currentLink, "bin", binName)
}

func TestResolveCodexBinaryManagedDaemonFollowAndFallback(t *testing.T) {
	origLookup := lookupUserShellEnvValue
	defer func() { lookupUserShellEnvValue = origLookup }()
	lookupUserShellEnvValue = func([]string, string) (string, error) {
		return "", fmt.Errorf("shell unavailable")
	}

	t.Run("picks managed daemon when newer than npm PATH codex", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink npm codex layout tested on non-windows")
		}
		root := t.TempDir()
		npmRoot := filepath.Join(root, "npm-global")
		writeFakeNPMCodex(t, npmRoot, "0.176.0")
		codexHome := filepath.Join(root, ".codex")
		daemonBin := writeFakeManagedDaemonCodex(t, codexHome, "0.177.3")

		env := []string{"HOME=" + root, "PATH=" + filepath.Join(npmRoot, "bin")}
		got, err := ResolveCodexBinaryDetailed(env, "codex", nil)
		if err != nil {
			t.Fatalf("ResolveCodexBinaryDetailed: %v", err)
		}
		if got.Source != BinarySourceManagedDaemon {
			t.Fatalf("source = %q, want %q", got.Source, BinarySourceManagedDaemon)
		}
		assertResolvedExecutablePath(t, got.Path, daemonBin)
	})

	t.Run("keeps PATH codex when PATH version is equal or newer", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink npm codex layout tested on non-windows")
		}
		root := t.TempDir()
		npmRoot := filepath.Join(root, "npm-global")
		pathCodex := writeFakeNPMCodex(t, npmRoot, "0.178.0")
		codexHome := filepath.Join(root, ".codex")
		writeFakeManagedDaemonCodex(t, codexHome, "0.177.3")

		env := []string{"HOME=" + root, "PATH=" + filepath.Join(npmRoot, "bin")}
		got, err := ResolveCodexBinaryDetailed(env, "codex", nil)
		if err != nil {
			t.Fatalf("ResolveCodexBinaryDetailed: %v", err)
		}
		if got.Source != BinarySourceProcessPATH {
			t.Fatalf("source = %q, want %q", got.Source, BinarySourceProcessPATH)
		}
		assertResolvedExecutablePath(t, got.Path, pathCodex)
	})

	t.Run("falls back to managed daemon when PATH codex is missing", func(t *testing.T) {
		root := t.TempDir()
		codexHome := filepath.Join(root, ".codex")
		daemonBin := writeFakeManagedDaemonCodex(t, codexHome, "0.177.3")

		env := []string{"HOME=" + root, "USERPROFILE=" + root, "PATH=" + filepath.Join(root, "empty")}
		got, err := ResolveCodexBinaryDetailed(env, "", nil)
		if err != nil {
			t.Fatalf("ResolveCodexBinaryDetailed: %v", err)
		}
		if got.Source != BinarySourceManagedDaemon {
			t.Fatalf("source = %q, want %q", got.Source, BinarySourceManagedDaemon)
		}
		assertResolvedExecutablePath(t, got.Path, daemonBin)
	})

	t.Run("ignores broken managed daemon manifest and falls back to PATH", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink npm codex layout tested on non-windows")
		}
		root := t.TempDir()
		npmRoot := filepath.Join(root, "npm-global")
		pathCodex := writeFakeNPMCodex(t, npmRoot, "0.176.0")
		badCurrent := filepath.Join(root, ".codex", "packages", "app-server-daemon", "current")
		if err := os.MkdirAll(badCurrent, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(badCurrent, "codex-package.json"), []byte(`{"version":"9.9.9","entrypoint":"bin/missing"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		env := []string{"HOME=" + root, "PATH=" + filepath.Join(npmRoot, "bin")}
		got, err := ResolveCodexBinaryDetailed(env, "codex", nil)
		if err != nil {
			t.Fatalf("ResolveCodexBinaryDetailed: %v", err)
		}
		if got.Source != BinarySourceProcessPATH {
			t.Fatalf("source = %q, want %q", got.Source, BinarySourceProcessPATH)
		}
		assertResolvedExecutablePath(t, got.Path, pathCodex)
	})

	t.Run("does not override explicit path or CODEX_REAL_BINARY", func(t *testing.T) {
		root := t.TempDir()
		codexHome := filepath.Join(root, ".codex")
		writeFakeManagedDaemonCodex(t, codexHome, "0.999.0")
		explicit := filepath.Join(root, "custom", executableNameForTest("codex"))
		writeExecutableFileForTest(t, explicit)

		gotCfg, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "USERPROFILE=" + root}, explicit, nil)
		if err != nil {
			t.Fatalf("explicit config: %v", err)
		}
		assertResolvedExecutablePath(t, gotCfg.Path, explicit)
		if gotCfg.Source != BinarySourceConfigOverride {
			t.Fatalf("source = %q, want %q", gotCfg.Source, BinarySourceConfigOverride)
		}

		gotEnv, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "USERPROFILE=" + root, CodexRealBinaryEnv + "=" + explicit}, "codex", nil)
		if err != nil {
			t.Fatalf("explicit env: %v", err)
		}
		assertResolvedExecutablePath(t, gotEnv.Path, explicit)
		if gotEnv.Source != BinarySourceEnvOverride {
			t.Fatalf("source = %q, want %q", gotEnv.Source, BinarySourceEnvOverride)
		}
	})

	t.Run("does not hijack non-codex dummy scripts on PATH", func(t *testing.T) {
		root := t.TempDir()
		codexHome := filepath.Join(root, ".codex")
		writeFakeManagedDaemonCodex(t, codexHome, "0.177.3")
		dummyDir := filepath.Join(root, "bin")
		dummyCodex := filepath.Join(dummyDir, executableNameForTest("codex"))
		writeExecutableFileForTest(t, dummyCodex)

		got, err := ResolveCodexBinaryDetailed([]string{"HOME=" + root, "USERPROFILE=" + root, "PATH=" + dummyDir}, "codex", nil)
		if err != nil {
			t.Fatalf("ResolveCodexBinaryDetailed dummy: %v", err)
		}
		assertResolvedExecutablePath(t, got.Path, dummyCodex)
		if got.Source != BinarySourceProcessPATH {
			t.Fatalf("source = %q, want %q", got.Source, BinarySourceProcessPATH)
		}
	})
}
