package codexdaemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const (
	// SocketOverrideEnv allows tests and isolated harnesses to point codex-live
	// directly at a specific Unix domain socket path without touching ~/.codex.
	SocketOverrideEnv = "CODEX_REMOTE_CODEX_LIVE_SOCK"

	defaultProbeTimeout = 2 * time.Second
)

// DaemonInfo describes the probed state of the shared Codex app-server daemon.
type DaemonInfo struct {
	Status              string `json:"status"`
	Backend             string `json:"backend,omitempty"`
	ManagedCodexPath    string `json:"managedCodexPath,omitempty"`
	ManagedCodexVersion string `json:"managedCodexVersion,omitempty"`
	SocketPath          string `json:"socketPath,omitempty"`
	CLIVersion          string `json:"cliVersion,omitempty"`
	AppServerVersion    string `json:"appServerVersion,omitempty"`
	BinaryPath          string `json:"binaryPath,omitempty"`
	Running             bool   `json:"running"`
	Reason              string `json:"reason,omitempty"`
}

type daemonCommandRunner func(ctx context.Context, binary string, env []string, args ...string) ([]byte, []byte, error)

var runDaemonCommand daemonCommandRunner = defaultDaemonCommandRunner

func defaultDaemonCommandRunner(ctx context.Context, binary string, env []string, args ...string) ([]byte, []byte, error) {
	cmd := execlaunch.CommandContextWithEnv(ctx, binary, env, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(entry, prefix))
		}
	}
	return strings.TrimSpace(os.Getenv(key))
}

// Probe checks whether a shared Codex app-server daemon is running and reachable.
func Probe(ctx context.Context, codexBinary string, env []string) (DaemonInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	binary := strings.TrimSpace(codexBinary)
	if binary == "" {
		binary = "codex"
	}
	if override := envValue(env, SocketOverrideEnv); override != "" {
		return DaemonInfo{
			Status:           "running",
			Backend:          "override",
			SocketPath:       override,
			AppServerVersion: "override",
			BinaryPath:       binary,
			Running:          true,
		}, nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, defaultProbeTimeout)
	defer cancel()

	stdout, stderr, err := runDaemonCommand(probeCtx, binary, env, "app-server", "daemon", "version")
	if err != nil {
		if errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
			reason := "探测 Codex 共享 daemon 超时。"
			return DaemonInfo{BinaryPath: binary, Reason: reason}, fmt.Errorf("%s", reason)
		}
		errMsg := strings.TrimSpace(string(stderr))
		if errMsg == "" {
			errMsg = strings.TrimSpace(string(stdout))
		}
		if errMsg == "" {
			errMsg = err.Error()
		}
		lower := strings.ToLower(errMsg)
		reason := fmt.Sprintf("Codex 共享 daemon 探测失败：%s", errMsg)
		if strings.Contains(lower, "unrecognized subcommand") || strings.Contains(lower, "unknown command") || strings.Contains(lower, "unexpected argument") {
			reason = "当前 Codex 版本不支持 app-server daemon，请升级 Codex CLI。"
		}
		return DaemonInfo{BinaryPath: binary, Reason: reason}, fmt.Errorf("%s", reason)
	}

	var info DaemonInfo
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		reason := "Codex 共享 daemon 未运行，请先打开 Codex 客户端或运行 `codex app-server daemon start`。"
		return DaemonInfo{BinaryPath: binary, Reason: reason}, fmt.Errorf("%s", reason)
	}
	if unmarshalErr := json.Unmarshal(trimmed, &info); unmarshalErr != nil {
		reason := fmt.Sprintf("解析 Codex daemon version 输出失败：%v", unmarshalErr)
		return DaemonInfo{BinaryPath: binary, Reason: reason}, fmt.Errorf("%s", reason)
	}
	info.BinaryPath = binary
	info.Status = strings.TrimSpace(info.Status)
	info.SocketPath = strings.TrimSpace(info.SocketPath)
	info.Running = strings.EqualFold(info.Status, "running") && (info.SocketPath != "" || runtime.GOOS == "windows")
	if !info.Running {
		if info.Status == "" || strings.EqualFold(info.Status, "stopped") || strings.EqualFold(info.Status, "not_running") {
			info.Reason = "Codex 共享 daemon 未运行，请先打开 Codex 客户端或运行 `codex app-server daemon start`。"
		} else {
			info.Reason = fmt.Sprintf("Codex 共享 daemon 当前状态不可用（status=%s）。", info.Status)
		}
		return info, fmt.Errorf("%s", info.Reason)
	}
	if runtime.GOOS != "windows" && info.SocketPath != "" {
		if _, statErr := os.Stat(info.SocketPath); statErr != nil {
			info.Running = false
			info.Reason = fmt.Sprintf("Codex 共享 daemon socket 不可访问（%s）：%v", info.SocketPath, statErr)
			return info, fmt.Errorf("%s", info.Reason)
		}
	}
	return info, nil
}

// DefaultControlSocketPath returns the standard Codex shared daemon control socket path.
func DefaultControlSocketPath() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".codex", "app-server-control", "app-server-control.sock")
}
