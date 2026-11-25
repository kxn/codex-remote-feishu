package daemon

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/kxn/codex-remote-feishu/internal/app/install"
	relayruntime "github.com/kxn/codex-remote-feishu/internal/runtime"
)

func (a *App) currentBinaryPath() (string, error) {
	if strings.TrimSpace(a.headlessRuntime.BinaryPath) != "" {
		return a.headlessRuntime.BinaryPath, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(executable)
	if err == nil {
		return resolved, nil
	}
	return executable, nil
}

func (a *App) installStatePath() string {
	if strings.TrimSpace(a.headlessRuntime.Paths.DataDir) != "" {
		return filepath.Join(a.headlessRuntime.Paths.DataDir, "install-state.json")
	}
	paths, err := relayruntime.DefaultPaths()
	if err != nil {
		return filepath.Join(".", "install-state.json")
	}
	return filepath.Join(paths.DataDir, "install-state.json")
}

func loadInstallStateIfPresent(path string) (*install.InstallState, error) {
	state, err := install.LoadState(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return &state, nil
}

func (a *App) currentBinaryVersion() string {
	return strings.TrimSpace(a.serverIdentity.Version)
}
