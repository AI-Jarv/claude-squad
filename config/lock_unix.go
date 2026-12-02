//go:build !windows

package config

import (
	"fmt"
	"os"
	"syscall"
)

// lockStateFile takes an exclusive advisory lock on lockPath, creating the file if
// needed, and returns a function that releases it. It blocks until the lock is
// free. The lock file is never removed: removing it would let two processes hold
// "the" lock on two different files.
func lockStateFile(lockPath string) (unlock func(), err error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, fmt.Errorf("failed to open state lock: %w", err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("failed to lock state: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
