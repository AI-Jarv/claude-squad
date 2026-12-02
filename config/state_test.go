package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func statePathForTest(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir, err := GetConfigDir()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	dir, err = filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	return filepath.Join(dir, StateFileName)
}

func TestUpdateStateRefusesAnUnparseableFile(t *testing.T) {
	path := statePathForTest(t)
	broken := []byte(`{"help_screens_seen": 1, "instances": [{"title": "a"`)
	require.NoError(t, os.WriteFile(path, broken, 0o644))

	err := UpdateState(func(s *State) error {
		s.HelpScreensSeen = 9
		return nil
	})
	require.Error(t, err, "a file that cannot be parsed must not be treated as empty and overwritten")

	state := &State{}
	require.Error(t, state.SaveInstances(json.RawMessage("[]")))
	require.Error(t, state.SetHelpScreensSeen(2))

	onDisk, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, broken, onDisk, "the file is left exactly as it was")
}

func TestUpdateStateWritesNothingWhenTheChangeFails(t *testing.T) {
	path := statePathForTest(t)
	require.NoError(t, UpdateState(func(s *State) error {
		s.HelpScreensSeen = 5
		return nil
	}))
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	err = UpdateState(func(s *State) error {
		s.HelpScreensSeen = 6
		return assert.AnError
	})
	require.ErrorIs(t, err, assert.AnError)

	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestLoadStateCreatesTheFileAndLeavesNoTemporaryFiles(t *testing.T) {
	path := statePathForTest(t)
	state := LoadState()
	assert.Equal(t, uint32(0), state.GetHelpScreensSeen())
	require.FileExists(t, path)

	require.NoError(t, state.SetHelpScreensSeen(1))
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{StateFileName, LockFileName}, names)
}

// A reader that does not take the lock must still never see a partial file: every
// read during a run of writes parses, and holds a whole list.
func TestReadersNeverSeeAPartialFile(t *testing.T) {
	path := statePathForTest(t)
	big := make([]map[string]string, 200)
	for i := range big {
		big[i] = map[string]string{"title": "an instance with a reasonably long title", "path": "/a/long/path/to/a/worktree"}
	}
	payload, err := json.Marshal(big)
	require.NoError(t, err)
	require.NoError(t, (&State{}).SaveInstances(payload))

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		state := &State{}
		for i := 0; i < 200; i++ {
			assert.NoError(t, state.SaveInstances(payload))
		}
		close(stop)
	}()

	reads := 0
	for {
		select {
		case <-stop:
			wg.Wait()
			assert.Greater(t, reads, 0)
			return
		default:
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		var s State
		require.NoError(t, json.Unmarshal(data, &s), "read %d saw a partial file", reads)
		var list []map[string]string
		require.NoError(t, json.Unmarshal(s.InstancesData, &list))
		require.Len(t, list, len(big))
		reads++
	}
}

func TestConcurrentFieldUpdatesAreNotLost(t *testing.T) {
	statePathForTest(t)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.NoError(t, UpdateState(func(s *State) error {
				s.HelpScreensSeen |= 1 << uint(i)
				return nil
			}))
		}()
	}
	wg.Wait()
	assert.Equal(t, ^uint32(0), LoadState().GetHelpScreensSeen())
}

func TestHelpFlagsFromTwoProcessesAreCombined(t *testing.T) {
	statePathForTest(t)
	a, b := LoadState(), LoadState()
	require.NoError(t, a.SetHelpScreensSeen(a.GetHelpScreensSeen()|1))
	require.NoError(t, b.SetHelpScreensSeen(b.GetHelpScreensSeen()|4)) // b never saw a's bit
	assert.Equal(t, uint32(5), LoadState().GetHelpScreensSeen())
	assert.Equal(t, uint32(5), b.GetHelpScreensSeen())
}

func TestWriteKeepsAPrivateFileMode(t *testing.T) {
	path := statePathForTest(t)
	require.NoError(t, LoadState().SetHelpScreensSeen(1))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())

	require.NoError(t, os.Chmod(path, 0o600))
	require.NoError(t, LoadState().SetHelpScreensSeen(2))
	info, err = os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// Deterministic: while the lock is held, a writer does not get in; once it is
// released, it does.
func TestUpdateStateWaitsForTheLock(t *testing.T) {
	path := statePathForTest(t)
	unlock, err := lockStateFile(filepath.Join(filepath.Dir(path), LockFileName))
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		done <- UpdateState(func(s *State) error {
			s.HelpScreensSeen = 1
			return nil
		})
	}()

	select {
	case err := <-done:
		unlock()
		t.Fatalf("UpdateState finished while the lock was held (err=%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	_, statErr := os.Stat(path)
	assert.True(t, os.IsNotExist(statErr), "nothing is written while the lock is held")

	unlock()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("UpdateState did not finish after the lock was released")
	}
}

func TestUpdateStateGivesUpOnAStuckLock(t *testing.T) {
	path := statePathForTest(t)
	old := lockTimeout
	lockTimeout = 200 * time.Millisecond
	defer func() { lockTimeout = old }()

	unlock, err := lockStateFile(filepath.Join(filepath.Dir(path), LockFileName))
	require.NoError(t, err)
	defer unlock()

	err = UpdateState(func(*State) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "locked by another process")
}

func tempFilesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var found []string
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			found = append(found, e.Name())
		}
	}
	return found
}

func TestAFailedWriteLeavesNoTemporaryFile(t *testing.T) {
	path := statePathForTest(t)
	// A non-empty directory where the state file should be: reading it fails.
	require.NoError(t, os.MkdirAll(filepath.Join(path, "x"), 0o755))
	require.Error(t, UpdateState(func(*State) error { return nil }))
	assert.Empty(t, tempFilesIn(t, filepath.Dir(path)))

	// And the rename itself failing: write straight to the directory path.
	require.Error(t, writeStateFile(path, DefaultState()))
	assert.Empty(t, tempFilesIn(t, filepath.Dir(path)))
}

func TestAWriteRemovesTemporaryFilesAKilledWriterLeft(t *testing.T) {
	path := statePathForTest(t)
	leftover := filepath.Join(filepath.Dir(path), StateFileName+".tmp-123456")
	require.NoError(t, os.WriteFile(leftover, []byte("partial"), 0o600))
	require.NoError(t, LoadState().SetHelpScreensSeen(1))
	assert.Empty(t, tempFilesIn(t, filepath.Dir(path)))
}

func TestAZeroLengthStateFileIsTreatedAsMissing(t *testing.T) {
	path := statePathForTest(t)
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	state, err := LoadStateStrict()
	require.NoError(t, err)
	assert.JSONEq(t, "[]", string(state.GetInstances()))
	require.NoError(t, state.SetHelpScreensSeen(1))
	assert.Equal(t, uint32(1), LoadState().GetHelpScreensSeen())
}

func TestACorruptStateFileIsAnErrorToStrictLoadAndOnlyResetReplacesIt(t *testing.T) {
	path := statePathForTest(t)
	broken := []byte(`{"instances": [{"title": "a"`)
	require.NoError(t, os.WriteFile(path, broken, 0o644))

	_, err := LoadStateStrict()
	require.ErrorIs(t, err, ErrStateCorrupt)
	assert.JSONEq(t, "[]", string(LoadState().GetInstances()), "LoadState still falls back to defaults")

	require.NoError(t, LoadState().DeleteAllInstances())
	state, err := LoadStateStrict()
	require.NoError(t, err)
	assert.JSONEq(t, "[]", string(state.GetInstances()))

	aside, err := filepath.Glob(path + ".corrupt-*")
	require.NoError(t, err)
	require.Len(t, aside, 1)
	kept, err := os.ReadFile(aside[0])
	require.NoError(t, err)
	assert.Equal(t, broken, kept, "the unreadable file is kept, not destroyed")
}

func TestASymlinkedStateFileIsWrittenThroughTheLink(t *testing.T) {
	path := statePathForTest(t)
	target := filepath.Join(t.TempDir(), "real-state.json")
	require.NoError(t, os.WriteFile(target, []byte(`{"help_screens_seen": 0, "instances": []}`), 0o644))
	require.NoError(t, os.Symlink(target, path))

	require.NoError(t, LoadState().SetHelpScreensSeen(3))

	info, err := os.Lstat(path)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the link is still a link")
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"help_screens_seen": 3`)

	// The lock is beside the real file, so a second path to the same file (another
	// link, from another config directory) takes the same lock.
	assert.FileExists(t, target+".lock")
	assert.NoFileExists(t, filepath.Join(filepath.Dir(path), LockFileName))
}
