//go:build !windows

package config

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// lockStateFile takes an exclusive advisory lock on lockPath, creating the file if
// needed, and returns a function that releases it. It waits up to lockTimeout for
// the lock. The lock file is never removed: removing it would let two processes
// hold "the" lock on two different files.
func lockStateFile(lockPath string) (unlock func(), err error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, fmt.Errorf("failed to open state lock: %w", err)
	}
	deadline := time.Now().Add(lockTimeout)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			f.Close()
			return nil, fmt.Errorf("failed to lock state: %w", err)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("state file is locked by another process (waited %s)", lockTimeout)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
