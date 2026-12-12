//go:build !unix

package config

import "os"

func statDeviceInode(os.FileInfo) (uint64, uint64) {
	return 0, 0
}
