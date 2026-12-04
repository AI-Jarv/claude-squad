package config

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
)

// LockDelivery serializes independent senders to one native session. The existing
// advisory lock is released by the kernel even if a sender exits midway through input.
func LockDelivery(nativeName string) (func(), error) {
	dir, err := GetConfigDir()
	if err != nil {
		return nil, err
	}
	return lockStateFile(filepath.Join(dir, fmt.Sprintf("send-%x.lock", sha256.Sum256([]byte(nativeName)))))
}
