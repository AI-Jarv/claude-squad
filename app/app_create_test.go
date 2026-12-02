package app

import (
	"claude-squad/cmd/cmd_test"
	"claude-squad/config"
	"claude-squad/session"
	"claude-squad/session/tmux"
	"claude-squad/ui"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTmux stands in for the tmux server, so the dashboard's start can run in a test
// without one. It keeps the live session names and counts new-session commands.
type fakeTmux struct {
	t           *testing.T
	live        map[string]bool
	newSessions int
}

func (f *fakeTmux) session(title string) *tmux.TmuxSession {
	return tmux.NewTmuxSessionWithDeps(title, "claude", f, cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			if cmd.Args[1] == "has-session" && !f.live[strings.TrimPrefix(cmd.Args[2], "-t=")] {
				return fmt.Errorf("can't find session")
			}
			return nil
		},
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return []byte("output"), nil },
	})
}

func (f *fakeTmux) Start(cmd *exec.Cmd) (*os.File, error) {
	if cmd.Args[1] == "new-session" {
		f.newSessions++
		f.live[cmd.Args[4]] = true
	}
	return os.CreateTemp(f.t.TempDir(), "pty")
}

func (f *fakeTmux) Close() {}

func storedInstances(t *testing.T) []session.InstanceData {
	t.Helper()
	var rows []session.InstanceData
	require.NoError(t, json.Unmarshal(config.LoadState().GetInstances(), &rows))
	return rows
}

// The dashboard creates an instance through the shared routine: the name typed after
// 'n' is reserved in the stored list before anything is made, and a name that is
// taken is refused, shown as an error, and leaves the list as it was.
func TestNewInstanceGoesThroughTheSharedRoutine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := filepath.Join(t.TempDir(), "repo")
	for _, args := range [][]string{
		{"init", repo},
		{"-C", repo, "config", "user.name", "Test User"},
		{"-C", repo, "config", "user.email", "test@example.com"},
		{"-C", repo, "commit", "--allow-empty", "-m", "initial"},
	} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}

	// The context is already cancelled so that the error box's timer returns at once.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	appState := config.LoadState()
	storage, err := session.NewStorage(appState)
	require.NoError(t, err)
	h := &home{
		ctx:          ctx,
		spinner:      spinner.New(spinner.WithSpinner(spinner.MiniDot)),
		menu:         ui.NewMenu(),
		tabbedWindow: ui.NewTabbedWindow(ui.NewPreviewPane(), ui.NewDiffPane(), ui.NewTerminalPane()),
		errBox:       ui.NewErrBox(),
		storage:      storage,
		appConfig:    config.DefaultConfig(),
		appState:     appState,
		state:        stateDefault,
	}
	h.list = ui.NewList(&h.spinner, false)
	h.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 120, Height: 40})
	f := &fakeTmux{t: t, live: map[string]bool{}}

	// nameAndStart does what 'n', a name and Enter do, with the fake tmux in place,
	// and returns the message the background start sends back.
	nameAndStart := func(title string) instanceStartedMsg {
		instance, err := session.NewInstance(session.InstanceOptions{Title: title, Path: repo, Program: "claude"})
		require.NoError(t, err)
		instance.SetTmuxSession(f.session(title))
		h.newInstanceFinalizer = h.list.AddInstance(instance)
		h.list.SetSelectedInstance(h.list.NumInstances() - 1)
		h.state = stateNew
		h.keySent = true // skip the menu highlight round trip

		_, cmd := h.handleKeyPress(tea.KeyMsg{Type: tea.KeyEnter})
		require.NotNil(t, cmd)
		batch, ok := cmd().(tea.BatchMsg)
		require.True(t, ok, "the start must be a background command")
		assert.False(t, instance.Started(), "the start must not run in the key handler")
		for _, c := range batch {
			if started, ok := c().(instanceStartedMsg); ok {
				return started
			}
		}
		t.Fatal("no instanceStartedMsg")
		return instanceStartedMsg{}
	}

	started := nameAndStart("agent")
	require.NoError(t, started.err)
	rows := storedInstances(t)
	require.Len(t, rows, 1, "the routine stores the instance itself")
	assert.Equal(t, "agent", rows[0].Title)
	assert.False(t, rows[0].Creating)
	h.Update(started)
	assert.Equal(t, 1, h.list.NumInstances())

	// "a gent" and "agent" share a tmux session name.
	require.Equal(t, tmux.SessionName("agent"), tmux.SessionName("a gent"))
	h.state = stateDefault
	refused := nameAndStart("a gent")
	require.ErrorIs(t, refused.err, session.ErrTitleExists)
	h.Update(refused)

	assert.Equal(t, 1, h.list.NumInstances(), "the refused instance is removed from the list")
	assert.Equal(t, "agent", h.list.GetInstances()[0].Title)
	assert.Len(t, storedInstances(t), 1)
	assert.Equal(t, 1, f.newSessions, "nothing may be made for a refused name")
	assert.Contains(t, h.errBox.String(), "already exists")
}
