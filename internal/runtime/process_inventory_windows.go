//go:build windows

package relayruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unsafe"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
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
	hasJSRuntime := false
	for {
		pid := int(entry.ProcessID)
		if pid > 0 {
			if proc, ok := inspectWindowsUserProcess(pid, int(entry.ParentProcessID), selfSID); ok {
				if isJSRuntimeExecutable(proc.ExePath) {
					hasJSRuntime = true
				}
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
	if hasJSRuntime {
		enrichWindowsJSRuntimeCommandLines(procs)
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

	exePath := queryWindowsProcessImagePath(hProc)
	startTime, _ := processStartTimeFromHandle(hProc)
	return HostProcess{
		PID:       pid,
		PPID:      ppid,
		StartTime: startTime,
		ExePath:   exePath,
		RealExe:   canonicalInventoryPath(exePath),
		CmdLine:   filepath.Base(exePath),
	}, true
}

func queryWindowsProcessImagePath(hProc windows.Handle) string {
	size := uint32(1024)
	for size <= 32768 {
		buf := make([]uint16, size)
		n := uint32(len(buf))
		err := windows.QueryFullProcessImageName(hProc, 0, &buf[0], &n)
		if err == nil {
			return windows.UTF16ToString(buf[:n])
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			return ""
		}
		size *= 2
	}
	return ""
}

type windowsCIMProcessInfo struct {
	ProcessId       int    `json:"ProcessId"`
	ParentProcessId int    `json:"ParentProcessId"`
	CommandLine     string `json:"CommandLine"`
}

func enrichWindowsJSRuntimeCommandLines(procs []HostProcess) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := execlaunch.CommandContext(ctx,
		"powershell.exe",
		"-NoProfile",
		"-NonInteractive",
		"-Command",
		"[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; $OutputEncoding = [System.Text.Encoding]::UTF8; Get-CimInstance Win32_Process | Select-Object ProcessId,ParentProcessId,CommandLine | ConvertTo-Json -Compress",
	)
	out, err := cmd.Output()
	if err != nil {
		return
	}
	trimmed := bytes.TrimPrefix(bytes.TrimSpace(out), []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimSpace(trimmed)
	if len(trimmed) == 0 {
		return
	}
	var items []windowsCIMProcessInfo
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return
		}
	} else {
		var single windowsCIMProcessInfo
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return
		}
		items = []windowsCIMProcessInfo{single}
	}
	byPID := make(map[int]windowsCIMProcessInfo, len(items))
	for _, item := range items {
		if item.ProcessId > 0 && strings.TrimSpace(item.CommandLine) != "" {
			byPID[item.ProcessId] = item
		}
	}
	for i := range procs {
		if !isJSRuntimeExecutable(procs[i].ExePath) {
			continue
		}
		info, ok := byPID[procs[i].PID]
		if !ok {
			continue
		}
		if procs[i].PPID > 0 && info.ParentProcessId > 0 && procs[i].PPID != info.ParentProcessId {
			continue
		}
		procs[i].CmdLine = strings.TrimSpace(info.CommandLine)
		procs[i].Args = splitWindowsCommandLine(info.CommandLine)
	}
}

func splitWindowsCommandLine(raw string) []string {
	var args []string
	var cur strings.Builder
	inQuote := false
	hasToken := false
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case r == '"':
			inQuote = !inQuote
			hasToken = true
		case !inQuote && unicode.IsSpace(r):
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteRune(r)
			hasToken = true
		}
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args
}
