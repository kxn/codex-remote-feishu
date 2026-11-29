package relayruntime

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestExpandProcessTreePIDs(t *testing.T) {
	procs := []HostProcess{
		{PID: 100, PPID: 1},
		{PID: 101, PPID: 100},
		{PID: 102, PPID: 101},
		{PID: 200, PPID: 1},
		{PID: 201, PPID: 200},
	}
	excluded := ExpandProcessTreePIDs(procs, []int{100})
	for _, wantIn := range []int{100, 101, 102} {
		if !excluded[wantIn] {
			t.Fatalf("expected PID %d in excluded tree", wantIn)
		}
	}
	for _, wantOut := range []int{200, 201} {
		if excluded[wantOut] {
			t.Fatalf("did not expect PID %d in excluded tree", wantOut)
		}
	}
}

func TestMatchBackendExternalProcessesPrecision(t *testing.T) {
	root := t.TempDir()
	pkgRoot := filepath.Join(root, "node_modules", "@openai", "codex")
	resolved := filepath.Join(root, "bin", "codex")
	realEntry := filepath.Join(pkgRoot, "bin", "codex.js")
	vendorBin := filepath.Join(pkgRoot, "node_modules", "@openai", "codex-linux-x64", "vendor", "bin", "codex")
	otherBin := filepath.Join(root, "other", "server")
	relayBin := filepath.Join(root, "bin", "codex-remote")
	nodeBin := "/usr/bin/node"

	procs := []HostProcess{
		{PID: 10, PPID: 1, ExePath: resolved, RealExe: realEntry},                                            // direct symlink match
		{PID: 11, PPID: 1, ExePath: vendorBin, RealExe: vendorBin},                                           // inside npm PackageRoot
		{PID: 12, PPID: 1, ExePath: nodeBin, RealExe: nodeBin, Args: []string{nodeBin, realEntry, "--help"}}, // node launching codex.js
		{PID: 13, PPID: 100, ExePath: vendorBin, RealExe: vendorBin},                                         // daemon child -> excluded
		{PID: 14, PPID: 1, ExePath: relayBin, RealExe: relayBin},                                             // codex-remote itself -> excluded
		{PID: 15, PPID: 1, ExePath: nodeBin, RealExe: nodeBin, Args: []string{nodeBin, otherBin}},            // unrelated node process -> excluded
		{PID: 16, PPID: 1, ExePath: otherBin, RealExe: otherBin, Args: []string{otherBin, "--tag", "codex"}}, // naive arg substring -> excluded
	}

	excluded := ExpandProcessTreePIDs(procs, []int{100})
	matched := MatchBackendExternalProcesses(procs, BackendProcessMatchOptions{
		Backend:        "codex",
		ResolvedBinary: resolved,
		RealBinary:     realEntry,
		ExcludePIDs:    excluded,
	})
	if len(matched) != 3 {
		t.Fatalf("matched %d external processes, want 3: %#v", len(matched), matched)
	}
	if matched[0].PID != 10 || matched[1].PID != 11 || matched[2].PID != 12 {
		t.Fatalf("unexpected matched PIDs: %#v", matched)
	}
}

func TestListCurrentUserProcessesAndTerminateVerified(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("process inventory unsupported on this OS")
	}

	procs, err := ListCurrentUserProcesses()
	if err != nil {
		t.Fatalf("ListCurrentUserProcesses: %v", err)
	}
	selfPID := os.Getpid()
	foundSelf := false
	for _, p := range procs {
		if p.PID == selfPID {
			foundSelf = true
			if p.StartTime.IsZero() {
				t.Fatalf("expected non-zero StartTime for self PID %d", selfPID)
			}
			break
		}
	}
	if !foundSelf {
		t.Fatalf("did not find self PID %d in current user processes (%d entries)", selfPID, len(procs))
	}

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("powershell.exe", "-NoProfile", "-Command", "Start-Sleep -Seconds 30")
	} else {
		cmd = exec.Command("sleep", "30")
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child sleep: %v", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	childPID := cmd.Process.Pid
	startTime, ok := processStartTime(childPID)
	if !ok {
		t.Fatalf("expected startTime for child PID %d", childPID)
	}

	// Wrong startTime must refuse to kill (PID-reuse safety).
	wrongStart := startTime.Add(-10 * time.Minute)
	if err := TerminateVerifiedProcess(ProcessTarget{PID: childPID, StartTime: wrongStart}, time.Second); !errors.Is(err, ErrProcessPIDReused) {
		t.Fatalf("expected ErrProcessPIDReused, got %v", err)
	}
	if !processAlive(childPID) {
		t.Fatal("child process was killed despite mismatched start time")
	}

	// Matching startTime cleanly terminates the child.
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	if err := TerminateVerifiedProcess(ProcessTarget{PID: childPID, StartTime: startTime}, 2*time.Second); err != nil {
		t.Fatalf("TerminateVerifiedProcess: %v", err)
	}
	<-done
}
