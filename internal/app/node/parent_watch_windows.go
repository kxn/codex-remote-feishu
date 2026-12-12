//go:build windows

package node

import (
	"context"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

func watchParentProcessExit(ctx context.Context, cancel context.CancelFunc) {
	if ctx == nil || cancel == nil {
		return
	}
	ppid := os.Getppid()
	if ppid <= 0 {
		return
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(ppid))
	if err != nil {
		cancel()
		return
	}
	go func() {
		defer func() {
			_ = windows.CloseHandle(handle)
		}()
		for ctx.Err() == nil {
			ev, waitErr := windows.WaitForSingleObject(handle, 250)
			if waitErr == nil && ev == uint32(windows.WAIT_TIMEOUT) {
				continue
			}
			cancel()
			time.AfterFunc(3*time.Second, func() {
				os.Exit(0)
			})
			return
		}
	}()
}
