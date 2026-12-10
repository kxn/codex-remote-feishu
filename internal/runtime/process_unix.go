//go:build !windows

package relayruntime

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/execlaunch"
)

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	return err == nil || err == syscall.EPERM
}

func terminateVerifiedProcess(target ProcessTarget, grace time.Duration) error {
	if target.PID <= 0 {
		return nil
	}
	if err := verifyUnixProcessStartTime(target); err != nil {
		return err
	}
	if !processAlive(target.PID) || isZombieProcess(target.PID) {
		return nil
	}
	if reaped, err := reapExitedChild(target.PID); err != nil {
		return err
	} else if reaped {
		return nil
	}
	if grace <= 0 {
		grace = 5 * time.Second
	}
	if err := signalUnixTarget(target.PID, syscall.SIGTERM); err != nil && !processSignalDone(err) {
		return err
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if reaped, err := reapExitedChild(target.PID); err != nil {
			return err
		} else if reaped {
			return nil
		}
		if !processAlive(target.PID) || isZombieProcess(target.PID) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if reaped, err := reapExitedChild(target.PID); err != nil {
		return err
	} else if reaped {
		return nil
	}
	if !processAlive(target.PID) || isZombieProcess(target.PID) {
		return nil
	}
	// Re-verify process identity right before SIGKILL in case the original process exited and the PID was reused during grace.
	if err := verifyUnixProcessStartTime(target); err != nil {
		return err
	}
	if err := signalUnixTarget(target.PID, syscall.SIGKILL); err != nil && !processSignalDone(err) {
		return err
	}
	killDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(killDeadline) {
		if reaped, err := reapExitedChild(target.PID); err != nil {
			return err
		} else if reaped {
			return nil
		}
		if !processAlive(target.PID) || isZombieProcess(target.PID) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !processAlive(target.PID) || isZombieProcess(target.PID) {
		return nil
	}
	return fmt.Errorf("process %d still alive after SIGKILL timeout", target.PID)
}

func verifyUnixProcessStartTime(target ProcessTarget) error {
	if !processAlive(target.PID) || isZombieProcess(target.PID) {
		return nil
	}
	actual, ok := processStartTime(target.PID)
	if !ok {
		if !processAlive(target.PID) || isZombieProcess(target.PID) {
			return nil
		}
		return fmt.Errorf("%w: pid=%d start time unavailable while process alive", ErrProcessPIDReused, target.PID)
	}
	diff := actual.Sub(target.StartTime)
	if diff < 0 {
		diff = -diff
	}
	if diff > 2*time.Second {
		return fmt.Errorf("%w: pid=%d expected=%s actual=%s", ErrProcessPIDReused, target.PID, target.StartTime.UTC().Format(time.RFC3339Nano), actual.UTC().Format(time.RFC3339Nano))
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
	initialPGID, pgidErr := syscall.Getpgid(pid)
	ownGroup := pgidErr == nil && initialPGID == pid && initialPGID > 1 && initialPGID != syscall.Getpgrp()
	defer func() {
		if ownGroup {
			cleanupUnixProcessGroup(initialPGID)
		}
	}()
	if reaped, err := reapExitedChild(pid); err != nil {
		return err
	} else if reaped {
		return nil
	}
	if processAlive(pid) {
		if err := signalUnixTarget(pid, syscall.SIGTERM); err != nil && !processSignalDone(err) {
			return err
		}
		deadline := time.Now().Add(grace)
		for time.Now().Before(deadline) {
			if reaped, err := reapExitedChild(pid); err != nil {
				return err
			} else if reaped {
				return nil
			}
			if !processAlive(pid) {
				return nil
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if reaped, err := reapExitedChild(pid); err != nil {
		return err
	} else if reaped {
		return nil
	}
	if !processAlive(pid) {
		return nil
	}
	if err := signalUnixTarget(pid, syscall.SIGKILL); err != nil && !processSignalDone(err) {
		return err
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if reaped, err := reapExitedChild(pid); err != nil {
			return err
		} else if reaped {
			return nil
		}
		if !processAlive(pid) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !processAlive(pid) {
		return nil
	}
	return fmt.Errorf("process %d still alive after SIGKILL timeout", pid)
}

func cleanupUnixProcessGroup(pgid int) {
	if pgid <= 1 || pgid == syscall.Getpgrp() {
		return
	}
	if err := syscall.Kill(-pgid, 0); err != nil {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pgid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

func reapExitedChild(pid int) (bool, error) {
	if pid <= 0 {
		return false, nil
	}
	var status syscall.WaitStatus
	waited, err := syscall.Wait4(pid, &status, syscall.WNOHANG, nil)
	if errors.Is(err, syscall.ECHILD) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return waited == pid, nil
}

func signalUnixTarget(pid int, sig syscall.Signal) error {
	if pid <= 0 {
		return nil
	}
	if pgid, err := syscall.Getpgid(pid); err == nil && pgid == pid && pgid != syscall.Getpgrp() {
		if killErr := syscall.Kill(-pgid, sig); killErr == nil || !errors.Is(killErr, syscall.ESRCH) {
			return killErr
		}
	}
	return syscall.Kill(pid, sig)
}

func processSignalDone(err error) bool {
	return err == nil || errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}

func prepareDetachedProcess(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	execlaunch.Prepare(cmd)
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
}
