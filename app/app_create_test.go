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
	"time"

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
	h.appConfig.MaxInstances = 1
	h.state = stateDefault
	over := nameAndStart("second")
	require.ErrorIs(t, over.err, session.ErrInstanceLimit)
	h.Update(over)
	require.Len(t, storedInstances(t), 1)
	h.appConfig.MaxInstances = 2
	h.state = stateDefault
	second := nameAndStart("second")
	require.NoError(t, second.err)
	h.Update(second)
	require.Len(t, storedInstances(t), 2)

}

// Another process reserved "busy" and is creating it, or died doing so; this
// dashboard loaded the reservation. A tmux session of that name is live, and may be
// an orphan the creator refuses to touch. Killing the row here removes the stored
// entry and the row, and nothing else: no session is killed, no worktree removed.
func TestKillingAReservationRemovesOnlyItsEntry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	worktree := filepath.Join(t.TempDir(), "busy-worktree")
	require.NoError(t, os.MkdirAll(worktree, 0755))
	raw, err := json.Marshal([]session.InstanceData{{
		Title: "busy", Status: session.Paused, Creating: true, CreatedAt: time.Now(), Branch: "me/busy",
		Worktree: session.GitWorktreeData{RepoPath: t.TempDir(), WorktreePath: worktree, BranchName: "me/busy"},
	}})
	require.NoError(t, err)
	require.NoError(t, config.LoadState().SaveInstances(raw))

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

	instances, err := storage.LoadInstances()
	require.NoError(t, err)
	require.Len(t, instances, 1)
	busy := instances[0]
	require.True(t, busy.Creating())
	// Every tmux command the instance issues is recorded; the session is live.
	var tmuxCmds []string
	busy.SetTmuxSession(tmux.NewTmuxSessionWithDeps("busy", "claude", &fakeTmux{t: t, live: map[string]bool{}}, cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			tmuxCmds = append(tmuxCmds, strings.Join(cmd.Args, " "))
			return nil
		},
		OutputFunc: func(cmd *exec.Cmd) ([]byte, error) {
			tmuxCmds = append(tmuxCmds, strings.Join(cmd.Args, " "))
			return []byte("output"), nil
		},
	}))
	h.list.AddInstance(busy)()
	h.list.SetSelectedInstance(0)

	h.keySent = true // skip the menu highlight round trip
	h.handleKeyPress(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("D")})
	require.Equal(t, stateConfirm, h.state)
	message := reservationKillMessage(busy)
	for _, name := range []string{"tmux session claudesquad_busy", "worktree " + worktree, "branch me/busy"} {
		assert.Contains(t, message, name)
	}
	assert.Len(t, storedInstances(t), 1, "nothing is removed before the user confirms")

	h.handleKeyPress(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	assert.Equal(t, stateDefault, h.state)
	assert.Empty(t, storedInstances(t), "the reservation is removed from the stored list")
	assert.Equal(t, 0, h.list.NumInstances())
	assert.Empty(t, tmuxCmds, "no tmux command may be issued for a reservation, kill-session least of all")
	assert.DirExists(t, worktree, "the worktree path named by a reservation is not removed")
}

// The creator can finish between the question and the answer. The entry is then an
// instance like any other, and "remove its list entry only" no longer applies:
// nothing is removed, and the user is told.
func TestRemoveReservationRefusesAFinishedInstance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	created := time.Now()
	row := session.InstanceData{Title: "done", Status: session.Paused, Creating: true, CreatedAt: created}
	save := func() {
		raw, err := json.Marshal([]session.InstanceData{row})
		require.NoError(t, err)
		require.NoError(t, config.LoadState().SaveInstances(raw))
	}
	save()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	appState := config.LoadState()
	storage, err := session.NewStorage(appState)
	require.NoError(t, err)
	h := &home{ctx: ctx, errBox: ui.NewErrBox(), storage: storage, spinner: spinner.New()}
	h.list = ui.NewList(&h.spinner, false)
	instances, err := storage.LoadInstances()
	require.NoError(t, err)
	h.list.AddInstance(instances[0])()

	row.Creating = false
	save()
	msg := h.removeReservation(instances[0])()
	err, ok := msg.(error)
	require.True(t, ok)
	require.ErrorIs(t, err, session.ErrNotReservation)
	assert.Len(t, storedInstances(t), 1)
	assert.Equal(t, 1, h.list.NumInstances())
}

// loadedDashboard returns a dashboard that has loaded these stored rows (all paused,
// so nothing is attached), and the log of every tmux command its instances issue.
func loadedDashboard(t *testing.T, rows ...session.InstanceData) (*home, []*session.Instance, *[]string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	storeRows(t, rows...)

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
		keySent:      true, // skip the menu highlight round trip
	}
	h.list = ui.NewList(&h.spinner, false)
	h.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 120, Height: 40})

	instances, err := storage.LoadInstances()
	require.NoError(t, err)
	tmuxCmds := &[]string{}
	record := func(cmd *exec.Cmd) { *tmuxCmds = append(*tmuxCmds, strings.Join(cmd.Args, " ")) }
	for _, instance := range instances {
		instance.SetTmuxSession(tmux.NewTmuxSessionWithDeps(instance.Title, "claude", &fakeTmux{t: t, live: map[string]bool{}}, cmd_test.MockCmdExec{
			RunFunc:    func(cmd *exec.Cmd) error { record(cmd); return nil },
			OutputFunc: func(cmd *exec.Cmd) ([]byte, error) { record(cmd); return []byte("output"), nil },
		}))
		h.list.AddInstance(instance)()
	}
	return h, instances, tmuxCmds
}

func storeRows(t *testing.T, rows ...session.InstanceData) {
	t.Helper()
	raw, err := json.Marshal(rows)
	require.NoError(t, err)
	require.NoError(t, config.LoadState().SaveInstances(raw))
}

func press(h *home, key string) {
	h.keySent = true
	h.handleKeyPress(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
}

func pausedRow(title string, creating bool) session.InstanceData {
	return session.InstanceData{
		Title: title, Status: session.Paused, Creating: creating, CreatedAt: time.Now(), Branch: "me/" + title,
		Worktree: session.GitWorktreeData{RepoPath: "/nonexistent/repo", WorktreePath: "/nonexistent/" + title, BranchName: "me/" + title},
	}
}

// The selection can move while the question is open (a start that finishes selects
// its own row). The answer applies to the row that was asked about: the reservation
// goes, and the row selected by then is neither removed nor killed.
func TestConfirmingARemovalActsOnTheRowItAskedAbout(t *testing.T) {
	h, instances, tmuxCmds := loadedDashboard(t, pausedRow("busy", true), pausedRow("other", false))
	h.list.SetSelectedInstance(0)

	press(h, "D")
	require.Equal(t, stateConfirm, h.state)
	h.list.SelectInstance(instances[1])
	press(h, "y")

	rows := storedInstances(t)
	require.Len(t, rows, 1)
	assert.Equal(t, "other", rows[0].Title)
	require.Equal(t, 1, h.list.NumInstances())
	assert.Same(t, instances[1], h.list.GetSelectedInstance(), "the other row stays, and stays selected")
	assert.Empty(t, *tmuxCmds, "nothing may be killed")
}

// A creator whose start fails removes its own reservation. A dashboard that loaded
// the reservation still shows the row; killing it clears the row, which has nothing
// stored behind it, and touches nothing else.
func TestKillingAReservationThatIsAlreadyGoneClearsItsRow(t *testing.T) {
	t.Run("gone before the kill key", func(t *testing.T) {
		h, _, tmuxCmds := loadedDashboard(t, pausedRow("busy", true), pausedRow("other", false))
		h.list.SetSelectedInstance(0)
		storeRows(t, pausedRow("other", false))

		press(h, "D")
		assert.Equal(t, stateDefault, h.state, "there is nothing to ask")
		require.Equal(t, 1, h.list.NumInstances())
		assert.Equal(t, "other", h.list.GetInstances()[0].Title)
		assert.Contains(t, h.errBox.String(), "already removed")
		assert.Empty(t, *tmuxCmds)
	})

	t.Run("gone, and the name taken again, before the answer", func(t *testing.T) {
		h, _, tmuxCmds := loadedDashboard(t, pausedRow("busy", true))
		press(h, "D")
		require.Equal(t, stateConfirm, h.state)
		replacement := pausedRow("busy", true)
		replacement.CreatedAt = replacement.CreatedAt.Add(time.Hour)
		storeRows(t, replacement)

		press(h, "y")
		assert.Equal(t, 0, h.list.NumInstances())
		assert.Len(t, storedInstances(t), 1, "the other instance's entry is not removed")
		assert.Contains(t, h.errBox.String(), "already removed")
		assert.Empty(t, *tmuxCmds)
	})
}

// Another dashboard killed "x" and a new "x" was created: same tmux session name,
// different instance. This dashboard still lists the old one. Pausing it would kill
// the session of that name, and resuming would attach to it; both are refused.
func TestPauseAndResumeRefuseAnInstanceThatWasReplaced(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		status    session.Status
		rows      func(old session.InstanceData) []session.InstanceData
	}{
		{"resume, replaced", "r", session.Paused, func(old session.InstanceData) []session.InstanceData {
			old.CreatedAt = old.CreatedAt.Add(time.Hour)
			return []session.InstanceData{old}
		}},
		{"pause, replaced", "c", session.Running, func(old session.InstanceData) []session.InstanceData {
			old.CreatedAt = old.CreatedAt.Add(time.Hour)
			return []session.InstanceData{old}
		}},
		{"pause, removed", "c", session.Running, func(session.InstanceData) []session.InstanceData { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := pausedRow("x", false)
			h, instances, tmuxCmds := loadedDashboard(t, old)
			// The checkout help has been seen, so 'c' pauses at once.
			require.NoError(t, h.appState.SetHelpScreensSeen(^uint32(0)))
			instances[0].SetStatus(tc.status)
			storeRows(t, tc.rows(old)...)

			press(h, tc.key)
			assert.Equal(t, tc.status, instances[0].Status, "the instance is left as it was")
			assert.Empty(t, *tmuxCmds, "no tmux command may be issued for a session that is not this instance's")
			if len(tc.rows(old)) > 0 {
				assert.Contains(t, h.errBox.String(), "different instance")
			} else {
				assert.Contains(t, h.errBox.String(), "instance not found")
			}
		})
	}
}
