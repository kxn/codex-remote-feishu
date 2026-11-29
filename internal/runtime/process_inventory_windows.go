//go:build windows

package relayruntime

import (
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func listCurrentUserProcesses() ([]HostProcess, error) {
	selfSID, err := currentProcessUserSID()
	if err != nil {
		return nil, err
	}

	handle, _, callErr := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if handle == invalidHandle {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return nil, callErr
		}
		return nil, syscall.EINVAL
	}
	snapshot := windows.Handle(handle)
	defer windows.CloseHandle(snapshot)

	entry := processEntry32{Size: uint32(unsafe.Sizeof(processEntry32{}))}
	ret, _, callErr := procProcess32FirstW.Call(uintptr(snapshot), uintptr(unsafe.Pointer(&entry)))
	if ret == 0 {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return nil, callErr
		}
		return nil, nil
	}

	procs := make([]HostProcess, 0, 64)
	for {
		pid := int(entry.ProcessID)
		if pid > 0 {
			if proc, ok := inspectWindowsUserProcess(pid, int(entry.ParentProcessID), selfSID); ok {
				procs = append(procs, proc)
			}
		}
		ret, _, callErr = procProcess32NextW.Call(uintptr(snapshot), uintptr(unsafe.Pointer(&entry)))
		if ret != 0 {
			continue
		}
		if callErr == syscall.ERROR_NO_MORE_FILES || callErr == windows.ERROR_NO_MORE_FILES {
			break
		}
		break
	}
	return procs, nil
}

func currentProcessUserSID() (*windows.SID, error) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return nil, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	return user.User.Sid, nil
}

func inspectWindowsUserProcess(pid, ppid int, selfSID *windows.SID) (HostProcess, bool) {
	hProc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return HostProcess{}, false
	}
	defer windows.CloseHandle(hProc)

	var token windows.Token
	if err := windows.OpenProcessToken(hProc, windows.TOKEN_QUERY, &token); err != nil {
		return HostProcess{}, false
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil || !windows.EqualSid(user.User.Sid, selfSID) {
		return HostProcess{}, false
	}

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	exePath := ""
	if err := windows.QueryFullProcessImageName(hProc, 0, &buf[0], &size); err == nil {
		exePath = windows.UTF16ToString(buf[:size])
	}
	startTime, _ := processStartTime(pid)
	return HostProcess{
		PID:       pid,
		PPID:      ppid,
		StartTime: startTime,
		ExePath:   exePath,
		RealExe:   canonicalInventoryPath(exePath),
		CmdLine:   filepath.Base(exePath),
	}, true
}
