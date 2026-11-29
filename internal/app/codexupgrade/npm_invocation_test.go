package codexupgrade

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsNPMUsesInstalledNodeWithoutShellOrWorkingDirectoryGuess(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "node_modules", "npm", "bin", "npm-cli.js")
	if err := os.MkdirAll(filepath.Dir(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{script, filepath.Join(root, "node.exe")} {
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	executable, args, err := windowsNPMInvocation(filepath.Join(root, "npm.cmd"), []string{"install", "-g", "@openai/codex@0.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	if executable != filepath.Join(root, "node.exe") || len(args) != 4 || args[0] != script || args[3] != "@openai/codex@0.2.0" {
		t.Fatalf("wrong native npm invocation: %s %v", executable, args)
	}
	if _, _, err = windowsNPMInvocation(filepath.Join(root, "other.cmd"), nil); err == nil {
		t.Fatal("arbitrary shell launcher accepted")
	}
	if err = os.Remove(script); err != nil {
		t.Fatal(err)
	}
	if _, _, err = windowsNPMInvocation(filepath.Join(root, "npm.cmd"), nil); err == nil {
		t.Fatal("missing npm native source accepted")
	}
}

func TestWindowsNPMInvocationResolvesSeparatePATHNodeForUpgradedAppDataNpmCmd(t *testing.T) {
	appDataNpm := filepath.Join(t.TempDir(), "npm")
	nodeDir := filepath.Join(t.TempDir(), "nodejs")
	script := filepath.Join(appDataNpm, "node_modules", "npm", "bin", "npm-cli.js")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nodeExe := filepath.Join(nodeDir, "node.exe")
	if err := os.WriteFile(script, []byte("// npm-cli"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nodeExe, []byte("MZ"), 0o755); err != nil {
		t.Fatal(err)
	}
	executable, args, err := windowsNPMInvocationWithEnv(
		filepath.Join(appDataNpm, "npm.cmd"),
		[]string{"view", "@openai/codex", "version"},
		[]string{"PATH=" + nodeDir},
	)
	if err != nil {
		t.Fatalf("windowsNPMInvocationWithEnv: %v", err)
	}
	if executable != nodeExe || len(args) != 4 || args[0] != script {
		t.Fatalf("got executable=%q args=%#v, want %q [%s ...]", executable, args, nodeExe, script)
	}
}
