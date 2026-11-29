//go:build windows

package execlaunch

import (
	"os"
	"os/exec"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const th32csSnapProcess = 0x00000002

type winProcessEntry32 struct {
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

var (
	kernel32DLL                   = windows.NewLazySystemDLL("kernel32.dll")
	procCreateToolhelp32SnapshotW = kernel32DLL.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW           = kernel32DLL.NewProc("Process32FirstW")
	procProcess32NextW            = kernel32DLL.NewProc("Process32NextW")
)

// killWindowsProcessTree terminates the root process and any descendants created
// during its lifetime so timed-out .cmd/node child trees cannot orphan children or hold pipes.
func killWindowsProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return os.ErrProcessDone
	}
	rootPID := cmd.Process.Pid
	rootHandle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(rootPID))
	if err != nil {
		return cmd.Process.Kill()
	}
	defer windows.CloseHandle(rootHandle)

	rootStart, hasRootStart := processCreationTime(rootHandle)
	if treePIDs, treeErr := collectProcessTreePostOrder(rootPID); treeErr == nil {
		for _, pid := range treePIDs {
			if pid <= 0 || pid == rootPID {
				continue
			}
			childHandle, openErr := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
			if openErr != nil {
				continue
			}
			childStart, hasChildStart := processCreationTime(childHandle)
			if !hasRootStart || !hasChildStart || !childStart.Before(rootStart.Add(-2*time.Second)) {
				_ = windows.TerminateProcess(childHandle, 1)
				_, _ = windows.WaitForSingleObject(childHandle, 200)
			}
			windows.CloseHandle(childHandle)
		}
	}
	if err := windows.TerminateProcess(rootHandle, 1); err != nil {
		waitRes, waitErr := windows.WaitForSingleObject(rootHandle, 0)
		if waitErr == nil && waitRes == uint32(windows.WAIT_OBJECT_0) {
			return os.ErrProcessDone
		}
		return cmd.Process.Kill()
	}
	return nil
}

func processCreationTime(handle windows.Handle) (time.Time, bool) {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, creation.Nanoseconds()), true
}

func collectProcessTreePostOrder(rootPID int) ([]int, error) {
	snapRaw, _, err := procCreateToolhelp32SnapshotW.Call(uintptr(th32csSnapProcess), 0)
	snap := windows.Handle(snapRaw)
	if snap == 0 || snap == windows.InvalidHandle {
		return nil, err
	}
	defer windows.CloseHandle(snap)

	var entry winProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	r1, _, err := procProcess32FirstW.Call(uintptr(snap), uintptr(unsafe.Pointer(&entry)))
	if r1 == 0 {
		return nil, err
	}

	children := map[int][]int{}
	for {
		pid := int(entry.ProcessID)
		ppid := int(entry.ParentProcessID)
		if pid > 0 && pid != ppid {
			children[ppid] = append(children[ppid], pid)
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		r1, _, _ = procProcess32NextW.Call(uintptr(snap), uintptr(unsafe.Pointer(&entry)))
		if r1 == 0 {
			break
		}
	}

	order := make([]int, 0, 8)
	visited := map[int]bool{}
	var walk func(int)
	walk = func(pid int) {
		if visited[pid] {
			return
		}
		visited[pid] = true
		for _, child := range children[pid] {
			walk(child)
		}
		order = append(order, pid)
	}
	walk(rootPID)
	return order, nil
}
