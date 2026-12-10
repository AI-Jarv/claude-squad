//go:build !windows

package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStateFileStamp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	empty, err := StateFileStamp()
	require.NoError(t, err)
	require.Equal(t, Stamp{}, empty, "no file, the zero stamp")

	require.NoError(t, UpdateState(func(s *State) error { s.HelpScreensSeen = 1; return nil }))
	first, err := StateFileStamp()
	require.NoError(t, err)
	require.NotEqual(t, empty, first)
	again, err := StateFileStamp()
	require.NoError(t, err)
	require.Equal(t, first, again, "an unchanged file has an unchanged stamp")
}

// A write of the same size that a coarse filesystem dates the same as the last one is
// still told apart: every write puts a new file in place, with another inode.
func TestStateFileStampSeesAWriteOfTheSameSizeAndTime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	require.NoError(t, UpdateState(func(s *State) error { s.HelpScreensSeen = 1; return nil }))
	before, err := StateFileStamp()
	require.NoError(t, err)

	require.NoError(t, UpdateState(func(s *State) error { s.HelpScreensSeen = 2; return nil })) // same size
	path := filepath.Join(home, ".claude-squad", StateFileName)
	require.NoError(t, os.Chtimes(path, time.Unix(0, before.ModNano), time.Unix(0, before.ModNano)))
	after, err := StateFileStamp()
	require.NoError(t, err)

	require.Equal(t, before.Size, after.Size)
	require.Equal(t, before.ModNano, after.ModNano)
	require.NotEqual(t, before, after, "the inode tells them apart")
}
