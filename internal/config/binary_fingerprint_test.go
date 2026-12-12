package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestComputeBinaryFingerprintChangesOnUpdate(t *testing.T) {
	root := t.TempDir()
	binPath := filepath.Join(root, executableNameForTest("opencode"))
	if err := os.WriteFile(binPath, []byte("binary-v1"), 0o755); err != nil {
		t.Fatal(err)
	}

	fp1 := ComputeBinaryFingerprint(ResolvedBackendBinary{
		Path:   binPath,
		Source: BinarySourceProcessPATH,
	})
	if fp1.Key() == "" {
		t.Fatal("expected non-empty fingerprint key")
	}

	if err := os.WriteFile(binPath, []byte("binary-v2-updated"), 0o755); err != nil {
		t.Fatal(err)
	}
	fp2 := ComputeBinaryFingerprint(ResolvedBackendBinary{
		Path:   binPath,
		Source: BinarySourceProcessPATH,
	})
	if fp2.Key() == fp1.Key() {
		t.Fatalf("expected fingerprint key to change after file overwrite, stayed %q", fp1.Key())
	}

	if runtime.GOOS != "windows" {
		npmRoot := filepath.Join(root, "npm")
		link := writeFakeNPMCodex(t, npmRoot, "0.176.0")
		fpNPM1 := ComputeBinaryFingerprint(ResolvedBackendBinary{Path: link, Source: BinarySourceProcessPATH})
		if fpNPM1.Version != "0.176.0" {
			t.Fatalf("npm fingerprint version = %q, want 0.176.0", fpNPM1.Version)
		}
		pkgJSON := filepath.Join(npmRoot, "lib", "node_modules", "@openai", "codex", "package.json")
		if err := os.WriteFile(pkgJSON, []byte(`{"name":"@openai/codex","version":"0.177.3"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		fpNPM2 := ComputeBinaryFingerprint(ResolvedBackendBinary{Path: link, Source: BinarySourceProcessPATH})
		if fpNPM2.Version != "0.177.3" || fpNPM2.Key() == fpNPM1.Key() {
			t.Fatalf("expected npm version bump to change fingerprint: fp1=%#v fp2=%#v", fpNPM1, fpNPM2)
		}
	}
}
