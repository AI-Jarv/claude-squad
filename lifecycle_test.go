package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func TestTargetedRecoveryExecutionIdentity(t *testing.T) {
	w := newWorld(t, "xterm-256color", true)
	first, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	t.Setenv("CS_EXECUTION_ID", first)
	launcher := filepath.Join(w.home, "fake-agent")
	require.NoError(t, os.WriteFile(launcher, []byte("#!/bin/sh\nprintf '%s' \"$CS_EXECUTION_ID\" > .fixture-execution\nexec sleep 120\n"), 0700))
	out, msg, _, code := w.run("--title", "bound", "--program", launcher, "--json")
	require.Equal(t, 0, code, msg)
	var row newSummary
	require.NoError(t, json.Unmarshal([]byte(out), &row))
	birth, err := time.Parse(time.RFC3339Nano, row.CreatedAt)
	require.NoError(t, err)
	sentinel := filepath.Join(row.Worktree, ".fixture-execution")
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(sentinel)
		return err == nil && len(data) == 0
	}, 3*time.Second, 20*time.Millisecond)
	// A new caller may never adopt an unmarked existing process.
	_, err = controlExecution(row.Title, birth, "recover", first)
	require.Error(t, err)
	require.NoError(t, exec.Command("tmux", "has-session", "-t", "="+row.Session).Run())
	_, err = controlLane(row.Title, birth, "hold")
	require.NoError(t, err)
	target := tmux.NewTmuxSession(row.Title, launcher)
	for _, invalid := range []string{"short", strings.Repeat("A", 64), strings.Repeat("c", 65)} {
		_, err = controlExecution(row.Title, birth, "recover", invalid)
		require.Error(t, err)
	}
	_, err = controlExecution(row.Title, time.Time{}, "recover", first)
	require.Error(t, err)
	_, err = controlExecution(row.Title, birth.Add(time.Second), "recover", first)
	require.Error(t, err)
	id, err := target.ObserveGeneration(birth)
	require.NoError(t, err)
	require.Empty(t, id)
	output, err := controlExecution(row.Title, birth, "recover", first)
	require.NoError(t, err)
	require.Equal(t, "recovered", output)
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(sentinel)
		return err == nil && string(data) == first
	}, 3*time.Second, 20*time.Millisecond)
	id, err = target.ObserveExecution(birth, first)
	require.NoError(t, err)
	require.NotEmpty(t, id)
	output, err = controlExecution(row.Title, birth, "recover", first)
	require.NoError(t, err)
	require.Equal(t, "already running", output)
	_, err = controlExecution(row.Title, birth, "recover", other)
	require.Error(t, err)
	same, err := target.ObserveExecution(birth, first)
	require.NoError(t, err)
	require.Equal(t, id, same)
	// The registry can still name the right instance while its live pane carries a stale birth.
	setBirth := func(stamp time.Time) {
		require.NoError(t, exec.Command("tmux", "set-environment", "-t", "="+row.Session,
			"CS_INSTANCE_BIRTH", stamp.UTC().Format(time.RFC3339Nano)).Run())
	}
	setBirth(birth.Add(time.Second))
	_, err = controlExecution(row.Title, birth, "recover", first)
	require.ErrorContains(t, err, "does not match the saved")
	require.NoError(t, exec.Command("tmux", "has-session", "-t", "="+row.Session).Run())
	setBirth(birth)
	_, err = controlLane(row.Title, birth, "hold")
	require.NoError(t, err)
	_, err = controlExecution(row.Title, birth, "recover", other)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(sentinel)
		return err == nil && string(data) == other
	}, 3*time.Second, 20*time.Millisecond)
}

func TestExecutionFlagCannotSelectGlobalOrUnboundRecovery(t *testing.T) {
	_ = newWorld(t, "xterm-256color", true)
	for _, flag := range []string{"execution-id", "title", "created-at"} {
		t.Cleanup(func() {
			_ = recoverCmd.Flags().Set(flag, "")
			recoverCmd.Flags().Lookup(flag).Changed = false
		})
	}
	flags := recoverCmd.Flags()
	require.NoError(t, flags.Set("execution-id", strings.Repeat("e", 64)))
	require.ErrorContains(t, recoverCmd.RunE(recoverCmd, nil), "exact --title")
	require.NoError(t, flags.Set("title", "unknown"))
	require.ErrorContains(t, recoverCmd.RunE(recoverCmd, nil), "exact birth")
	require.NoError(t, flags.Set("created-at", "2026-01-01T00:00:00Z"))
	require.NoError(t, flags.Set("execution-id", ""))
	require.ErrorContains(t, recoverCmd.RunE(recoverCmd, nil), "hexadecimal")
}
