//go:build windows

package relayruntime

import (
	"fmt"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
	"golang.org/x/sys/windows"
)

const windowsStillActive = 259

const (
	th32csSnapProcess = 0x00000002
	invalidHandle     = ^uintptr(0)
)

var (
	modKernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	procCreateToolhelp32Snapshot = modKernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW          = modKernel32.NewProc("Process32FirstW")
	procProcess32NextW           = modKernel32.NewProc("Process32NextW")
)

type processEntry32 struct {
	Size            uint32
	CntUsage        uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	CntThreads      uint32
	ParentProcessID uint32
	PcPriClassBase  int32
	Flags           uint32
	ExeFile         [windows.MAX_PATH]uint16
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		handle, err = windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			return false
		}
	}
	defer windows.CloseHandle(handle)
	return windowsHandleAlive(handle)
}

func windowsHandleAlive(handle windows.Handle) bool {
	if handle == 0 {
		return false
	}
	waitRes, err := windows.WaitForSingleObject(handle, 0)
	if err == nil {
		return waitRes == uint32(windows.WAIT_TIMEOUT)
	}
	var exitCode uint32
	if err := windows.GetExitCodeProcess(handle, &exitCode); err != nil {
		return false
	}
	return exitCode == windowsStillActive
}

func verifyWindowsHandleStartTime(pid int, handle windows.Handle, expected time.Time) error {
	actual, ok := processStartTimeFromHandle(handle)
	if !ok {
		if !windowsHandleAlive(handle) {
			return nil
		}
		return fmt.Errorf("%w: pid=%d start time unavailable while process alive", ErrProcessPIDReused, pid)
	}
	diff := actual.Sub(expected)
	if diff < 0 {
		diff = -diff
	}
	if diff > 2*time.Second {
		return fmt.Errorf("%w: pid=%d expected=%s actual=%s", ErrProcessPIDReused, pid, expected.UTC().Format(time.RFC3339Nano), actual.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

func terminateVerifiedProcess(target ProcessTarget, grace time.Duration) error {
	if target.PID <= 0 {
		return nil
	}
	if grace <= 0 {
		grace = 5 * time.Second
	}
	rootHandle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(target.PID))
	if err != nil {
		if !processAlive(target.PID) {
			return nil
		}
		return err
	}
	defer windows.CloseHandle(rootHandle)
	if err := verifyWindowsHandleStartTime(target.PID, rootHandle, target.StartTime); err != nil {
		return err
	}
	if !windowsHandleAlive(rootHandle) {
		return nil
	}

	pids, treeErr := processTreePostOrder(target.PID)
	if treeErr != nil {
		pids = []int{target.PID}
	}
	for _, currentPID := range pids {
		if currentPID <= 0 || currentPID == target.PID {
			continue
		}
		childHandle, openErr := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(currentPID))
		if openErr != nil {
			continue
		}
		childStart, ok := processStartTimeFromHandle(childHandle)
		if !windowsHandleAlive(childHandle) || (ok && childStart.Before(target.StartTime.Add(-2*time.Second))) {
			windows.CloseHandle(childHandle)
			continue
		}
		_ = windows.TerminateProcess(childHandle, 1)
		_, _ = windows.WaitForSingleObject(childHandle, 200)
		windows.CloseHandle(childHandle)
	}

	if err := verifyWindowsHandleStartTime(target.PID, rootHandle, target.StartTime); err != nil {
		return err
	}
	if windowsHandleAlive(rootHandle) {
		if err := windows.TerminateProcess(rootHandle, 1); err != nil && windowsHandleAlive(rootHandle) {
			return err
		}
		waitResult, err := windows.WaitForSingleObject(rootHandle, waitTimeoutMillis(grace))
		if err != nil {
			return err
		}
		if waitResult == uint32(windows.WAIT_TIMEOUT) && windowsHandleAlive(rootHandle) {
			return fmt.Errorf("process %d still alive after terminate timeout", target.PID)
		}
		if windowsHandleAlive(rootHandle) {
			return fmt.Errorf("process %d still alive after terminate", target.PID)
		}
	}
	return nil
}

func terminateProcess(pid int, grace time.Duration) error {
	if pid <= 0 {
		return nil
	}
	if grace <= 0 {
		grace = 5 * time.Second
	}
	pids, err := processTreePostOrder(pid)
	if err != nil {
		pids = []int{pid}
	}
	type openedHandle struct {
		pid    int
		handle windows.Handle
		root   bool
	}
	handles := make([]openedHandle, 0, len(pids))
	for _, currentPID := range pids {
		if currentPID <= 0 {
			continue
		}
		handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(currentPID))
		if err != nil {
			if currentPID == pid && processAlive(currentPID) {
				return err
			}
			continue
		}
		if !processAlive(currentPID) {
			windows.CloseHandle(handle)
			continue
		}
		if err := windows.TerminateProcess(handle, 1); err != nil {
			windows.CloseHandle(handle)
			if currentPID == pid && processAlive(currentPID) {
				return err
			}
			continue
		}
		handles = append(handles, openedHandle{pid: currentPID, handle: handle, root: currentPID == pid})
	}
	defer func() {
		for _, item := range handles {
			windows.CloseHandle(item.handle)
		}
	}()
	for _, item := range handles {
		timeout := uint32(200)
		if item.root {
			timeout = waitTimeoutMillis(grace)
		}
		waitResult, err := windows.WaitForSingleObject(item.handle, timeout)
		if err != nil {
			if item.root {
				return err
			}
			continue
		}
		switch waitResult {
		case uint32(windows.WAIT_OBJECT_0):
			continue
		case uint32(windows.WAIT_TIMEOUT):
			if !processAlive(item.pid) {
				continue
			}
			if item.root {
				return fmt.Errorf("process %d still alive after terminate timeout", item.pid)
			}
		default:
			if item.root {
				return fmt.Errorf("wait for process %d exit returned %d", item.pid, waitResult)
			}
		}
	}
	if processAlive(pid) {
		return fmt.Errorf("process %d still alive after terminate", pid)
	}
	return nil
}

func prepareDetachedProcess(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	execlaunch.Prepare(cmd)
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags &^= windows.CREATE_NEW_CONSOLE | windows.CREATE_NO_WINDOW
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS
}

func waitTimeoutMillis(grace time.Duration) uint32 {
	if grace <= 0 {
		return 0
	}
	ms := grace.Milliseconds()
	if ms <= 0 {
		return 1
	}
	if ms > int64(^uint32(0)>>1) {
		return ^uint32(0) >> 1
	}
	return uint32(ms)
}

func processTreePostOrder(rootPID int) ([]int, error) {
	if rootPID <= 0 {
		return nil, nil
	}
	relations, startTimes, err := snapshotProcessParents()
	if err != nil {
		return nil, err
	}
	ordered := make([]int, 0, 8)
	seen := map[int]bool{}
	var visit func(int)
	visit = func(pid int) {
		if pid <= 0 || seen[pid] {
			return
		}
		seen[pid] = true
		parentStart, hasParentStart := startTimes[pid]
		for _, child := range relations[pid] {
			if childStart, hasChildStart := startTimes[child]; hasParentStart && hasChildStart && childStart.Before(parentStart.Add(-2*time.Second)) {
				continue
			}
			visit(child)
		}
		ordered = append(ordered, pid)
	}
	visit(rootPID)
	return ordered, nil
}

func snapshotProcessParents() (map[int][]int, map[int]time.Time, error) {
	handle, _, callErr := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if handle == invalidHandle {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return nil, nil, callErr
		}
		return nil, nil, syscall.EINVAL
	}
	snapshot := windows.Handle(handle)
	defer windows.CloseHandle(snapshot)

	entry := processEntry32{Size: uint32(unsafe.Sizeof(processEntry32{}))}
	ret, _, callErr := procProcess32FirstW.Call(uintptr(snapshot), uintptr(unsafe.Pointer(&entry)))
	if ret == 0 {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return nil, nil, callErr
		}
		return map[int][]int{}, map[int]time.Time{}, nil
	}

	relations := map[int][]int{}
	startTimes := map[int]time.Time{}
	for {
		parent := int(entry.ParentProcessID)
		child := int(entry.ProcessID)
		if child > 0 {
			relations[parent] = append(relations[parent], child)
			if st, ok := processStartTime(child); ok {
				startTimes[child] = st
			}
		}
		ret, _, callErr = procProcess32NextW.Call(uintptr(snapshot), uintptr(unsafe.Pointer(&entry)))
		if ret != 0 {
			continue
		}
		if callErr == syscall.ERROR_NO_MORE_FILES || callErr == windows.ERROR_NO_MORE_FILES {
			break
		}
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return nil, nil, callErr
		}
		break
	}
	return relations, startTimes, nil
}
