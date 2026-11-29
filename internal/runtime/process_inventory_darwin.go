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
	uid := strconv.Itoa(os.Getuid())
	commOut, err := execlaunch.CommandContext(ctx, "ps", "-u", uid, "-ww", "-o", "pid=,ppid=,comm=").Output()
	if err != nil {
		return nil, err
	}
	argsByPID := listDarwinProcessArgsByPID(ctx, uid)
	lines := strings.Split(strings.ReplaceAll(string(commOut), "\r\n", "\n"), "\n")
	procs := make([]HostProcess, 0, len(lines))
	for _, line := range lines {
		pid, ppid, comm, ok := parseDarwinPSCommLine(line)
		if !ok {
			continue
		}
		argsLine := strings.TrimSpace(argsByPID[pid])
		exePath := ""
		if filepath.IsAbs(comm) {
			exePath = filepath.Clean(comm)
		}
		args := splitDarwinPSArgs(comm, argsLine)
		if exePath == "" && len(args) > 0 && filepath.IsAbs(args[0]) {
			exePath = filepath.Clean(args[0])
		}
		cmdLine := argsLine
		if cmdLine == "" {
			cmdLine = comm
		}
		startTime, _ := processStartTime(pid)
		procs = append(procs, HostProcess{
			PID:       pid,
			PPID:      ppid,
			StartTime: startTime,
			ExePath:   exePath,
			RealExe:   canonicalInventoryPath(exePath),
			Args:      args,
			CmdLine:   cmdLine,
		})
	}
	return procs, nil
}

func listDarwinProcessArgsByPID(ctx context.Context, uid string) map[int]string {
	out, err := execlaunch.CommandContext(ctx, "ps", "-u", uid, "-ww", "-o", "pid=,args=").Output()
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	result := make(map[int]string, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		idx := strings.IndexAny(trimmed, " \t")
		if idx < 0 {
			continue
		}
		pid, err := strconv.Atoi(trimmed[:idx])
		if err != nil || pid <= 0 {
			continue
		}
		result[pid] = strings.TrimSpace(trimmed[idx+1:])
	}
	return result
}

func parseDarwinPSCommLine(line string) (pid, ppid int, comm string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return 0, 0, "", false
	}
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i == 0 || i >= len(trimmed) {
		return 0, 0, "", false
	}
	pidVal, err := strconv.Atoi(trimmed[:i])
	if err != nil || pidVal <= 0 {
		return 0, 0, "", false
	}
	rest := strings.TrimSpace(trimmed[i:])
	j := 0
	for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	if j == 0 {
		return 0, 0, "", false
	}
	ppidVal, _ := strconv.Atoi(rest[:j])
	commVal := strings.TrimSpace(rest[j:])
	if commVal == "" {
		return 0, 0, "", false
	}
	return pidVal, ppidVal, commVal, true
}

func splitDarwinPSArgs(comm, argsLine string) []string {
	if argsLine == "" {
		if comm == "" {
			return nil
		}
		return []string{comm}
	}
	if comm != "" {
		if argsLine == comm {
			return []string{comm}
		}
		if strings.HasPrefix(argsLine, comm+" ") || strings.HasPrefix(argsLine, comm+"\t") {
			rest := strings.TrimSpace(argsLine[len(comm):])
			return append([]string{comm}, strings.Fields(rest)...)
		}
	}
	return strings.Fields(argsLine)
}

func isZombieProcess(pid int) bool {
	return false
}
