//go:build darwin

package relayruntime

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func listCurrentUserProcesses() ([]HostProcess, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContext(ctx, "ps", "-u", strconv.Itoa(os.Getuid()), "-ww", "-o", "pid=,ppid=,command=")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	procs := make([]HostProcess, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 3 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		args := fields[2:]
		exePath := ""
		if len(args) > 0 && filepath.IsAbs(args[0]) {
			exePath = filepath.Clean(args[0])
		}
		startTime, _ := processStartTime(pid)
		procs = append(procs, HostProcess{
			PID:       pid,
			PPID:      ppid,
			StartTime: startTime,
			ExePath:   exePath,
			RealExe:   canonicalInventoryPath(exePath),
			Args:      args,
			CmdLine:   strings.Join(args, " "),
		})
	}
	return procs, nil
}
