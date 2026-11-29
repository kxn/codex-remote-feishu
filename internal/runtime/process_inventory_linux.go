//go:build linux

package relayruntime

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func listCurrentUserProcesses() ([]HostProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Getuid())
	procs := make([]HostProcess, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		procDir := filepath.Join("/proc", entry.Name())
		info, err := os.Stat(procDir)
		if err != nil {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != uid {
			continue
		}
		statRaw, err := os.ReadFile(filepath.Join(procDir, "stat"))
		if err != nil {
			continue
		}
		state, ppid, ticks, ok := parseLinuxProcStat(statRaw)
		if !ok || state == 'Z' || state == 'X' {
			continue
		}
		startTime, _ := linuxStartTimeFromTicks(ticks)
		exePath, _ := os.Readlink(filepath.Join(procDir, "exe"))
		exePath = strings.TrimSuffix(strings.TrimSpace(exePath), " (deleted)")
		realExe := canonicalInventoryPath(exePath)
		args := readLinuxProcArgs(filepath.Join(procDir, "cmdline"))
		cwd, _ := os.Readlink(filepath.Join(procDir, "cwd"))
		procs = append(procs, HostProcess{
			PID:       pid,
			PPID:      ppid,
			StartTime: startTime,
			ExePath:   exePath,
			RealExe:   realExe,
			Args:      args,
			CmdLine:   strings.Join(args, " "),
			CWD:       strings.TrimSpace(cwd),
		})
	}
	return procs, nil
}

func readLinuxProcArgs(cmdlinePath string) []string {
	raw, err := os.ReadFile(cmdlinePath)
	if err != nil || len(raw) == 0 {
		return nil
	}
	parts := bytes.Split(raw, []byte{0})
	args := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		args = append(args, string(part))
	}
	return args
}
