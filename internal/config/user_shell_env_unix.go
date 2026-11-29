//go:build !windows

package config

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

const cleanUnixShellLookupBaselinePATH = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

func macOSUserLoginShell(env []string) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	username := ""
	if current, err := user.Current(); err == nil && strings.TrimSpace(current.Username) != "" {
		username = strings.TrimSpace(current.Username)
	}
	if username == "" {
		username = strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "USER"))
	}
	if username == "" {
		username = strings.TrimSpace(lookupPlatformEnvOrEmpty(env, "LOGNAME"))
	}
	if username == "" {
		ctxID, cancelID := context.WithTimeout(context.Background(), 2*time.Second)
		outID, errID := execlaunch.CommandContext(ctxID, "/usr/bin/id", "-un").Output()
		cancelID()
		if errID == nil {
			username = strings.TrimSpace(string(outID))
		}
	}
	if username == "" {
		return ""
	}
	for _, node := range []string{"/Search", "."} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		cmd := execlaunch.CommandContext(ctx, "/usr/bin/dscl", node, "-read", "/Users/"+username, "UserShell")
		out, err := cmd.Output()
		cancel()
		if err != nil {
			continue
		}
		line := strings.TrimSpace(string(out))
		if idx := strings.Index(line, "UserShell:"); idx >= 0 {
			if shell := strings.TrimSpace(line[idx+len("UserShell:"):]); shell != "" {
				return shell
			}
		}
	}
	return ""
}

func lookupPlatformShellEnvValue(env []string, key string) (string, error) {
	shellType, shellPath := detectUserShell(env)
	if shellPath == "" {
		return "", fmt.Errorf("lookup codex env %q: no supported user shell found", key)
	}
	nonce := newShellLookupNonce()
	startToken, endToken := shellLookupTokens(nonce)
	ctx, cancel := context.WithTimeout(context.Background(), codexShellLookupTimeout)
	defer cancel()

	cmd := execlaunch.CommandContext(ctx, shellPath, shellLookupArgsWithNonce(shellType, key, nonce)...)
	cmd.Env = buildShellLookupEnvForShell(env, key, shellType, shellPath)
	cmd.Stdin = nil
	cmd.Stderr = nil
	cmd.WaitDelay = 250 * time.Millisecond
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("lookup codex env %q pipe: %w", key, err)
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("lookup codex env %q via %s: %w", key, shellPath, err)
	}
	pgid := 0
	if cmd.Process != nil && cmd.Process.Pid > 0 {
		pgid = cmd.Process.Pid
	}

	type readResult struct {
		data []byte
		err  error
	}
	readDone := make(chan readResult, 1)
	go func() {
		buf, readErr := readUntilShellSentinelForTokens(stdoutPipe, 256*1024, startToken, endToken)
		readDone <- readResult{data: buf, err: readErr}
	}()

	var res readResult
	select {
	case res = <-readDone:
	case <-ctx.Done():
		if pgid > 0 {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
		_ = stdoutPipe.Close()
		res = <-readDone
	}

	// Terminate the shell process group once the sentinel is captured or on timeout
	// so background children cannot hold stdout/pipe FDs open and stall cmd.Wait().
	if pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	_ = stdoutPipe.Close()
	waitErr := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("lookup codex env %q: %w", key, context.DeadlineExceeded)
	}
	hasNonced := bytesContainsSentinelPair(res.data, []byte(startToken), []byte(endToken))
	value, parseErr := parseShellLookupValueWithTokens(res.data, startToken, endToken)
	if parseErr != nil && waitErr == nil {
		if legacyVal, legacyErr := parseShellLookupValue(res.data); legacyErr == nil {
			_ = res.err
			return legacyVal, nil
		}
	}
	if parseErr != nil {
		if waitErr != nil {
			return "", fmt.Errorf("lookup codex env %q via %s: %w", key, shellPath, waitErr)
		}
		return "", fmt.Errorf("lookup codex env %q via %s: %w", key, shellPath, parseErr)
	}
	if waitErr != nil && !hasNonced {
		return "", fmt.Errorf("lookup codex env %q via %s: %w", key, shellPath, waitErr)
	}
	_ = res.err
	return value, nil
}

func newShellLookupNonce() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return hex.EncodeToString(raw[:])
	}
	return fmt.Sprintf("%x", time.Now().UnixNano())
}

func bytesContainsSentinelPair(data, startMarker, endMarker []byte) bool {
	startIdx := bytes.Index(data, startMarker)
	if startIdx < 0 {
		return false
	}
	return bytes.Contains(data[startIdx+len(startMarker):], endMarker)
}

func readUntilShellSentinel(r io.Reader, limit int) ([]byte, error) {
	return readUntilShellSentinelForTokens(r, limit, codexShellLookupValueStart, codexShellLookupValueEnd)
}

func readUntilShellSentinelForTokens(r io.Reader, limit int, startToken, endToken string) ([]byte, error) {
	reader := bufio.NewReader(io.LimitReader(r, int64(limit)))
	var collected bytes.Buffer
	chunk := make([]byte, 4096)
	startMarker := []byte(startToken)
	endMarker := []byte(endToken)
	for {
		n, err := reader.Read(chunk)
		if n > 0 {
			collected.Write(chunk[:n])
			if bytesContainsSentinelPair(collected.Bytes(), startMarker, endMarker) {
				return collected.Bytes(), nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return collected.Bytes(), nil
			}
			return collected.Bytes(), err
		}
	}
}

func buildShellLookupEnv(env []string, key string) []string {
	return buildShellLookupEnvForShell(env, key, "", "")
}

func buildShellLookupEnvForShell(env []string, key string, shellType codexShellType, shellPath string) []string {
	probeEnv := ensureHomeEnv(append([]string{}, env...))
	scrubKeys := []string{
		"CONDA_SHLVL",
		"CONDA_PREFIX",
		"__MISE_DIFF",
		"__MISE_SESSION",
		"__MISE_ORIG_PATH",
		"MISE_SHELL",
		"DIRENV_DIFF",
		"DIRENV_DIR",
		"DIRENV_WATCHES",
		"HOMEBREW_PREFIX",
	}
	if shellType != codexShellSh {
		scrubKeys = append(scrubKeys, "ENV")
	}
	probeEnv = removePlatformEnv(probeEnv, scrubKeys...)
	for _, xdgKey := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if val := strings.TrimSpace(lookupPlatformEnvOrEmpty(probeEnv, xdgKey)); val != "" &&
			strings.Contains(filepath.ToSlash(filepath.Clean(val)), "/codex-remote-instances/") {
			probeEnv = removePlatformEnv(probeEnv, xdgKey)
		}
	}
	if strings.TrimSpace(lookupPlatformEnvOrEmpty(probeEnv, "SHELL")) == "" && strings.TrimSpace(shellPath) != "" {
		probeEnv = upsertPlatformEnv(probeEnv, "SHELL", strings.TrimSpace(shellPath))
	}
	probeEnv = upsertPlatformEnv(probeEnv, "TERM", "dumb")
	probeEnv = upsertPlatformEnv(probeEnv, "DISABLE_AUTO_UPDATE", "true")
	probeEnv = upsertPlatformEnv(probeEnv, "ZSH_DISABLE_COMPFIX", "true")
	probeEnv = upsertPlatformEnv(probeEnv, "POWERLEVEL9K_INSTANT_PROMPT", "off")
	if strings.EqualFold(strings.TrimSpace(key), "PATH") {
		// Probe from a minimal clean system PATH so stale PATH entries frozen into
		// systemd/launchd service units cannot leak into the user's fresh shell setup.
		probeEnv = upsertPlatformEnv(probeEnv, "PATH", cleanUnixShellLookupBaselinePATH)
	}
	return probeEnv
}

func currentUserShellFromNSS(uid string) string {
	uid = strings.TrimSpace(uid)
	if uid == "" || runtime.GOOS == "darwin" {
		return ""
	}
	getentPath, err := exec.LookPath("getent")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := execlaunch.CommandContext(ctx, getentPath, "passwd", uid).Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Split(strings.TrimSpace(line), ":")
		if len(fields) >= 7 {
			return strings.TrimSpace(fields[6])
		}
	}
	return ""
}

var _ = os.Stat
