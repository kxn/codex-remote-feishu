//go:build !windows

package execlaunch

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const headlessProcTreeEnvKey = "CODEX_REMOTE_PROC_TREE"

var headlessProcTreeSeq atomic.Uint64

// PrepareHeadlessProcessTree isolates cmd into its own Unix process group, stamps
// a unique environment marker so descendants that call setsid()/setpgid() remain
// identifiable, and returns a cleanup closure that kills the entire subtree after
// cancellation or exit.
func PrepareHeadlessProcessTree(cmd *exec.Cmd) func() {
	if cmd == nil {
		return func() {}
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true

	markerEntry := fmt.Sprintf("%s=%d-%d-%d", headlessProcTreeEnvKey, os.Getpid(), time.Now().UnixNano(), headlessProcTreeSeq.Add(1))
	baseEnv := cmd.Env
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	cmd.Env = replaceOrAppendEnvVar(baseEnv, headlessProcTreeEnvKey, markerEntry)

	prevCancel := cmd.Cancel
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			killHeadlessProcessTree(cmd.Process.Pid, markerEntry)
		}
		if prevCancel != nil {
			return prevCancel()
		}
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}

	return func() {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			killHeadlessProcessTree(cmd.Process.Pid, markerEntry)
		}
	}
}

func replaceOrAppendEnvVar(env []string, key, fullEntry string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, fullEntry)
}

func killHeadlessProcessTree(rootPID int, markerEntry string) {
	myPID := os.Getpid()
	myPGID, _ := syscall.Getpgid(myPID)
	myUID := uint32(os.Getuid())

	if rootPID > 0 {
		targets, pgids := collectProcTreeTargets(rootPID, markerEntry, myPID, myUID)
		killProcTargets(targets, pgids, rootPID, myPID, myPGID)
		// Second pass catches children forked during the kill window before rootPID exited.
		targets2, pgids2 := collectProcTreeTargets(rootPID, markerEntry, myPID, myUID)
		if len(targets2) > 0 || len(pgids2) > 0 {
			killProcTargets(targets2, pgids2, 0, myPID, myPGID)
		}
	}
}

func killProcTargets(pids, pgids map[int]bool, rootPID, myPID, myPGID int) {
	if rootPID > 0 && rootPID != myPID {
		if rootPID != myPGID {
			_ = syscall.Kill(-rootPID, syscall.SIGKILL)
		}
		_ = syscall.Kill(rootPID, syscall.SIGKILL)
	}
	for pgid := range pgids {
		if pgid <= 0 || pgid == myPGID || pgid == myPID {
			continue
		}
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	for pid := range pids {
		if pid <= 0 || pid == myPID {
			continue
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

func collectProcTreeTargets(rootPID int, markerEntry string, myPID int, myUID uint32) (map[int]bool, map[int]bool) {
	targets := map[int]bool{}
	pgids := map[int]bool{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return targets, pgids
	}

	childrenByPPID := map[int][]int{}
	pgidByPID := map[int]int{}
	markerBytes := []byte(markerEntry)

	for _, entry := range entries {
		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil || pid <= 0 || pid == myPID {
			continue
		}
		procDir := "/proc/" + entry.Name()
		info, statErr := os.Stat(procDir)
		if statErr != nil {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != myUID {
			continue
		}
		if ppid, pgid, ok := readProcPPIDAndPGID(procDir + "/stat"); ok {
			if pgid > 0 {
				pgidByPID[pid] = pgid
			}
			if ppid > 0 {
				childrenByPPID[ppid] = append(childrenByPPID[ppid], pid)
			}
		}
		if len(markerBytes) > 0 && procHasEnvMarker(procDir+"/environ", markerBytes) {
			targets[pid] = true
			if pgid := pgidByPID[pid]; pgid > 0 {
				pgids[pgid] = true
			}
		}
	}

	if rootPID > 0 {
		queue := []int{rootPID}
		seen := map[int]bool{rootPID: true}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, child := range childrenByPPID[cur] {
				if !seen[child] {
					seen[child] = true
					targets[child] = true
					if pgid := pgidByPID[child]; pgid > 0 {
						pgids[pgid] = true
					}
					queue = append(queue, child)
				}
			}
		}
	}
	return targets, pgids
}

func readProcPPIDAndPGID(statPath string) (ppid, pgid int, ok bool) {
	raw, err := os.ReadFile(statPath)
	if err != nil {
		return 0, 0, false
	}
	idx := bytes.LastIndexByte(raw, ')')
	if idx < 0 || idx+2 >= len(raw) {
		return 0, 0, false
	}
	fields := strings.Fields(string(raw[idx+1:]))
	// fields[0]=state, fields[1]=ppid, fields[2]=pgrp
	if len(fields) < 3 {
		return 0, 0, false
	}
	p, err1 := strconv.Atoi(fields[1])
	g, err2 := strconv.Atoi(fields[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return p, g, true
}

func procHasEnvMarker(environPath string, marker []byte) bool {
	raw, err := os.ReadFile(environPath)
	if err != nil || len(raw) == 0 {
		return false
	}
	for _, item := range bytes.Split(raw, []byte{0}) {
		if bytes.Equal(item, marker) {
			return true
		}
	}
	return false
}
