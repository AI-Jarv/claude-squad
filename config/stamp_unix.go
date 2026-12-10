//go:build !windows

package config

import (
	"os"
	"syscall"
)

// inodeOf returns the inode of the file, or 0 if the system does not say.
func inodeOf(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}
