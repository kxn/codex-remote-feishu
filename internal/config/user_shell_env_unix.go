//go:build !windows

package config

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/user"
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
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContext(ctx, "dscl", ".", "-read", "/Users/"+username, "UserShell")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(out))
	if idx := strings.Index(line, "UserShell:"); idx >= 0 {
		return strings.TrimSpace(line[idx+len("UserShell:"):])
	}
	return ""
}

func lookupPlatformShellEnvValue(env []string, key string) (string, error) {
	shellType, shellPath := detectUserShell(env)
	if shellPath == "" {
		return "", fmt.Errorf("lookup codex env %q: no supported user shell found", key)
	}
	ctx, cancel := context.WithTimeout(context.Background(), codexShellLookupTimeout)
	defer cancel()

	cmd := execlaunch.CommandContext(ctx, shellPath, shellLookupArgs(shellType, key)...)
	cmd.Env = buildShellLookupEnv(env, key)
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &cappedErrorWriter{buf: &stderrBuf, max: 1024}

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
		buf, readErr := readUntilShellSentinel(stdoutPipe, 256*1024)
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

	// Terminate the shell process group once the sentinel is captured so any
	// daemonized background child holding FDs open cannot block cmd.Wait().
	if pgid > 0 && bytes.Contains(res.data, []byte(codexShellLookupValueEnd)) {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	waitErr := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("lookup codex env %q: shell lookup timed out", key)
	}
	value, parseErr := parseShellLookupValue(res.data)
	if parseErr != nil {
		if waitErr != nil {
			return "", fmt.Errorf("lookup codex env %q via %s: %w", key, shellPath, waitErr)
		}
		return "", fmt.Errorf("lookup codex env %q via %s: %w", key, shellPath, parseErr)
	}
	if waitErr != nil && !bytes.Contains(res.data, []byte(codexShellLookupValueEnd)) {
		return "", fmt.Errorf("lookup codex env %q via %s: %w", key, shellPath, waitErr)
	}
	_ = res.err
	return value, nil
}

func readUntilShellSentinel(r io.Reader, limit int) ([]byte, error) {
	reader := bufio.NewReader(io.LimitReader(r, int64(limit)))
	var collected bytes.Buffer
	chunk := make([]byte, 4096)
	endMarker := []byte(codexShellLookupValueEnd)
	for {
		n, err := reader.Read(chunk)
		if n > 0 {
			collected.Write(chunk[:n])
			if bytes.Contains(collected.Bytes(), endMarker) {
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

type cappedErrorWriter struct {
	buf *bytes.Buffer
	max int
}

func (w *cappedErrorWriter) Write(p []byte) (int, error) {
	if w.buf != nil && w.buf.Len() < w.max {
		remain := w.max - w.buf.Len()
		if len(p) > remain {
			w.buf.Write(p[:remain])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}

func buildShellLookupEnv(env []string, key string) []string {
	probeEnv := ensureHomeEnv(append([]string{}, env...))
	probeEnv = removePlatformEnv(probeEnv, "CONDA_SHLVL", "__MISE_DIFF", "DIRENV_DIFF", "ENV")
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
