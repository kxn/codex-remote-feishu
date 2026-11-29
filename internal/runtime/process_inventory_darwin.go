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
	"golang.org/x/sys/unix"
)

const darwinProcStatZombie = 5 // SZOMB from <sys/proc.h>

func listCurrentUserProcesses() ([]HostProcess, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	uid := strconv.Itoa(os.Getuid())
	commOut, err := execlaunch.CommandContext(ctx, "/bin/ps", "-u", uid, "-x", "-ww", "-o", "pid=,ppid=,comm=").Output()
	if err != nil {
		return nil, err
	}
	argsByPID := listDarwinProcessArgsByPID(ctx, uid)
	lines := strings.Split(strings.ReplaceAll(string(commOut), "\r\n", "\n"), "\n")
	procs := make([]HostProcess, 0, len(lines))
	pids := make([]int, 0, len(lines))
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
		realExe := canonicalInventoryPath(exePath)
		args := splitDarwinPSArgs(comm, exePath, realExe, argsLine)
		if exePath == "" && len(args) > 0 && filepath.IsAbs(args[0]) {
			exePath = filepath.Clean(args[0])
			realExe = canonicalInventoryPath(exePath)
		}
		cmdLine := argsLine
		if cmdLine == "" {
			cmdLine = comm
		}
		startTime, _ := processStartTime(pid)
		pids = append(pids, pid)
		procs = append(procs, HostProcess{
			PID:       pid,
			PPID:      ppid,
			StartTime: startTime,
			ExePath:   exePath,
			RealExe:   realExe,
			Args:      args,
			CmdLine:   cmdLine,
		})
	}
	if cwds := batchDarwinProcessCWDs(ctx, pids); len(cwds) > 0 {
		for i := range procs {
			if cwd := cwds[procs[i].PID]; cwd != "" {
				procs[i].CWD = cwd
			}
		}
	}
	return procs, nil
}

func listDarwinProcessArgsByPID(ctx context.Context, uid string) map[int]string {
	out, err := execlaunch.CommandContext(ctx, "/bin/ps", "-u", uid, "-x", "-ww", "-o", "pid=,args=").Output()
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

func batchDarwinProcessCWDs(ctx context.Context, pids []int) map[int]string {
	if len(pids) == 0 {
		return nil
	}
	lsofBin := "/usr/sbin/lsof"
	if !isRegularFileStat(lsofBin) {
		lsofBin = "lsof"
	}
	// Chunk -p lists in case a user session has hundreds of processes.
	const batchSize = 128
	combined := make(map[int]string, len(pids))
	for start := 0; start < len(pids); start += batchSize {
		end := start + batchSize
		if end > len(pids) {
			end = len(pids)
		}
		parts := make([]string, 0, end-start)
		for _, pid := range pids[start:end] {
			if pid > 0 {
				parts = append(parts, strconv.Itoa(pid))
			}
		}
		if len(parts) == 0 {
			continue
		}
		lsofCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		out, err := execlaunch.CommandContext(lsofCtx, lsofBin, "-nP", "-a", "-d", "cwd", "-Fn", "-p", strings.Join(parts, ",")).Output()
		cancel()
		if len(out) > 0 {
			for pid, cwd := range parseDarwinLsofCWD(string(out)) {
				combined[pid] = cwd
			}
		} else if err != nil {
			continue
		}
	}
	return combined
}

func isZombieProcess(pid int) bool {
	if pid <= 0 {
		return false
	}
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || info == nil {
		return false
	}
	return info.Proc.P_stat == darwinProcStatZombie
}
