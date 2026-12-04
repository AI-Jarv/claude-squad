package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"claude-squad/config"
	"claude-squad/session"
	"claude-squad/session/tmux"
	"github.com/stretchr/testify/require"
)

func TestOneLaneHoldAndRecover(t *testing.T) {
	w := newWorld(t, "xterm-256color", true)
	newLane := func(name string) newSummary {
		out, msg, _, code := w.run("--title", name, "--program", "sleep 120", "--json")
		require.Equal(t, 0, code, msg)
		var res newSummary
		require.NoError(t, json.Unmarshal([]byte(out), &res))
		return res
	}
	a, b := newLane("alpha"), newLane("alpha-neighbor")
	birth, err := time.Parse(time.RFC3339Nano, a.CreatedAt)
	require.NoError(t, err)
	alive := func(s newSummary) bool { return exec.Command("tmux", "has-session", "-t", "="+s.Session).Run() == nil }
	kill := func(s newSummary) {
		require.NoError(t, exec.Command("tmux", "kill-session", "-t", "="+s.Session).Run())
	}
	dirty := filepath.Join(a.Worktree, "uncommitted.txt")
	require.NoError(t, os.WriteFile(dirty, []byte("keep me"), 0600))
	hold := func(name string) error {
		c := newHoldCmd()
		c.SetOut(new(bytes.Buffer))
		c.SetArgs([]string{"--title", name})
		return c.Execute()
	}
	require.Error(t, hold("alph"))
	_, err = controlLane(a.Title, birth.Add(time.Second), "hold")
	require.Error(t, err)
	require.True(t, alive(a))
	require.True(t, alive(b))
	require.NoError(t, hold(a.Title))
	require.False(t, alive(a))
	require.True(t, alive(b))
	require.NoError(t, hold(a.Title))
	// An open dashboard may still believe the held instance is running.
	state, err := config.LoadStateStrict()
	require.NoError(t, err)
	storage, err := session.NewStorage(state)
	require.NoError(t, err)
	actionRan := false
	err = storage.ChangeDashboardState(&session.Instance{Title: a.Title, CreatedAt: birth}, func() error { actionRan = true; return nil })
	require.Error(t, err)
	require.False(t, actionRan)
	// Global recovery may restart a crashed neighbor, but it must skip an intentional hold.
	kill(b)
	require.NoError(t, recoverCmd.RunE(recoverCmd, nil))
	require.True(t, alive(b))
	require.False(t, alive(a))
	// A single-lane recovery cannot restart the neighbor when both are held.
	require.NoError(t, hold(b.Title))
	restore := recoverCmd.Flags()
	require.NoError(t, restore.Set("title", a.Title))
	require.NoError(t, restore.Set("created-at", a.CreatedAt))
	t.Cleanup(func() {
		for _, name := range []string{"title", "created-at"} {
			_ = restore.Set(name, "")
			restore.Lookup(name).Changed = false
		}
	})
	require.NoError(t, recoverCmd.RunE(recoverCmd, nil))
	require.True(t, alive(a))
	require.False(t, alive(b))
	result, err := controlLane(a.Title, birth, "recover")
	require.NoError(t, err)
	require.Equal(t, "already running", result)
	content, err := os.ReadFile(dirty)
	require.NoError(t, err)
	require.Equal(t, "keep me", string(content))
	// A foreign session given the registered name must survive both hold and recover.
	kill(a)
	require.NoError(t, exec.Command("tmux", "new-session", "-d", "-s", tmux.SessionName(a.Title), "sleep 120").Run())
	require.Error(t, hold(a.Title))
	_, err = controlLane(a.Title, birth, "recover")
	require.Error(t, err)
	require.True(t, alive(a))
	require.False(t, alive(b))
}
