//go:build windows

package config

// lockStateFile is a no-op on Windows: state updates are still written atomically,
// but concurrent writers are not serialized there.
func lockStateFile(lockPath string) (unlock func(), err error) {
	_ = lockTimeout
	return func() {}, nil
}
