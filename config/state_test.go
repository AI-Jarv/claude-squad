package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func statePathForTest(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir, err := GetConfigDir()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o755))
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
