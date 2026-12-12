//go:build unix

package config

import (
	"os"
	"syscall"
)

func statDeviceInode(info os.FileInfo) (uint64, uint64) {
	if info == nil {
		return 0, 0
	}
	sys, ok := info.Sys().(*syscall.Stat_t)
	if !ok || sys == nil {
		return 0, 0
	}
	return uint64(sys.Dev), uint64(sys.Ino)
}
