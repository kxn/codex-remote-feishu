package wrapper

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

type mockTestBinary struct {
	once   sync.Once
	path   string
	dir    string
	err    error
	name   string
	target string
}

var (
	mockClaudeBinary = &mockTestBinary{name: "mockclaude", target: "./testkit/mockclaude/cmd/mockclaude"}
	mockCodexBinary  = &mockTestBinary{name: "mockcodex", target: "./testkit/mockcodex/cmd/mockcodex"}
)

func (b *mockTestBinary) build(repoRoot string) (string, error) {
	b.once.Do(func() {
		outputDir, err := os.MkdirTemp("", b.name+"-bin-*")
		if err != nil {
			b.err = err
			return
		}
		binaryName := b.name
		if runtime.GOOS == "windows" {
			binaryName += ".exe"
		}
		outputPath := filepath.Join(outputDir, binaryName)

		cmd := exec.Command("go", "build", "-o", outputPath, b.target)
		cmd.Dir = repoRoot
		output, err := cmd.CombinedOutput()
		if err != nil {
			_ = os.RemoveAll(outputDir)
			b.err = fmt.Errorf("go build %s: %w\n%s", b.target, err, string(output))
			return
		}
		b.dir = outputDir
		b.path = outputPath
	})
	return b.path, b.err
}

func cleanupMockTestBinaries() {
	for _, b := range []*mockTestBinary{mockClaudeBinary, mockCodexBinary} {
		if b.dir != "" {
			_ = os.RemoveAll(b.dir)
		}
	}
}

func installMockClaudeHelper(t *testing.T, scenario string) string {
	t.Helper()
	t.Setenv("MOCKCLAUDE_SCENARIO", scenario)

	path, err := mockClaudeBinary.build(wrapperTestRepoRoot(t))
	if err != nil {
		t.Fatalf("build mockclaude helper: %v", err)
	}
	return path
}

func installMockCodexHelper(t *testing.T) string {
	t.Helper()
	path, err := mockCodexBinary.build(wrapperTestRepoRoot(t))
	if err != nil {
		t.Fatalf("build mockcodex helper: %v", err)
	}
	return path
}
