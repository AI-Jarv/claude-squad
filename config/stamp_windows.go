//go:build windows

package config

import "os"

// inodeOf returns 0: there is no inode to use, so the stamp is the modification time
// and the size.
func inodeOf(os.FileInfo) uint64 { return 0 }
