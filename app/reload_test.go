package app

import (
	"claude-squad/config"
	"claude-squad/session"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var reloadT0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// row is a stored agent. Paused, so restoring it starts no tmux session.
func row(title string) session.InstanceData {
	return session.InstanceData{
		Title: title, Path: "/repo", Branch: "x/" + title, Status: session.Paused,
		Program: "claude", CreatedAt: reloadT0.Add(time.Duration(len(title)) * time.Second),
		Worktree: session.GitWorktreeData{RepoPath: "/repo", WorktreePath: "/wt/" + title, SessionName: title, BranchName: "x/" + title},
	}
}

// rowN is the n-th of a numbered series.
func rowN(n int) session.InstanceData {
	d := row(fmt.Sprintf("agent-%02d", n))
	d.CreatedAt = reloadT0.Add(time.Duration(n) * time.Minute)
	return d
}

// otherWriter replaces the stored list, as another process would.
func otherWriter(t *testing.T, rows ...session.InstanceData) {
	t.Helper()
	raw, err := json.Marshal(rows)
	require.NoError(t, err)
	require.NoError(t, config.LoadState().SaveInstances(raw))
}

// dashboardWith starts a dashboard on a state file holding rows, in its own HOME.
func dashboardWith(t *testing.T, rows ...session.InstanceData) *home {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	otherWriter(t, rows...)
	h := newSizedHome(t)
	storage, err := session.NewStorage(config.LoadState())
	require.NoError(t, err)
	h.storage = storage
	instances, err := storage.LoadInstances()
	require.NoError(t, err)
	for _, inst := range instances {
		h.list.AddInstance(inst)()
	}
	h.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 200, Height: 60})
	return h
}

func titlesInList(h *home) []string {
	var titles []string
	for _, inst := range h.list.GetInstances() {
		titles = append(titles, inst.Title)
	}
	return titles
}

func selectedTitle(h *home) string {
	if sel := h.list.GetSelectedInstance(); sel != nil {
		return sel.Title
	}
	return ""
}

func TestReloadNothingChanged(t *testing.T) {
	h := dashboardWith(t, row("a"), row("b"))
	assert.False(t, h.reloadStored())
	assert.Equal(t, []string{"a", "b"}, titlesInList(h))
}

func TestReloadAgentAddedElsewhere(t *testing.T) {
	h := dashboardWith(t, row("a"))
	a := h.list.GetSelectedInstance()

	otherWriter(t, row("a"), row("b")) // claude-squad new
	require.True(t, h.reloadStored())

	assert.Equal(t, []string{"a", "b"}, titlesInList(h))
	assert.Same(t, a, h.list.GetSelectedInstance(), "the selected agent is untouched")
	b := h.findInstance("b")
	require.NotNil(t, b)
	assert.True(t, b.Started(), "restored as the dashboard restores agents at launch")
	assert.Equal(t, "x/b", b.Branch)
	assert.False(t, h.reloadStored(), "and it is not added twice")
}

// An entry its creator has not finished shows as being created, and becomes a normal
// agent when the creator is done.
func TestReloadReservationThatFinishes(t *testing.T) {
	h := dashboardWith(t, row("a"))

	reservation := row("b")
	reservation.Creating = true
	otherWriter(t, row("a"), reservation)
	require.True(t, h.reloadStored())
	b := h.findInstance("b")
	require.NotNil(t, b)
	assert.True(t, b.Creating())

	finished := row("b")
	finished.Worktree.WorktreePath = "/wt/b-real"
	otherWriter(t, row("a"), finished)
	require.True(t, h.reloadStored())
	b2 := h.findInstance("b")
	require.NotNil(t, b2)
	assert.False(t, b2.Creating(), "the creator has finished")
	assert.Equal(t, "/wt/b-real", b2.GetWorktreePath())
	assert.Equal(t, []string{"a", "b"}, titlesInList(h), "in the same place")
	assert.False(t, h.reloadStored())
}

func TestReloadRemovedNotSelected(t *testing.T) {
	h := dashboardWith(t, row("a"), row("b"), row("c"))
	h.list.SetSelectedInstance(2)
	c := h.list.GetSelectedInstance()

	otherWriter(t, row("a"), row("c")) // b removed
	require.True(t, h.reloadStored())

	assert.Equal(t, []string{"a", "c"}, titlesInList(h))
	assert.Same(t, c, h.list.GetSelectedInstance(), "the same agent stays selected though its row moved")
}

func TestReloadRemovedSelected(t *testing.T) {
	t.Run("in the middle: the one after takes its place", func(t *testing.T) {
		h := dashboardWith(t, row("a"), row("b"), row("c"))
		h.list.SetSelectedInstance(1)
		otherWriter(t, row("a"), row("c"))
		require.True(t, h.reloadStored())
		assert.Equal(t, "c", selectedTitle(h))
	})
	t.Run("at the end: the one before", func(t *testing.T) {
		h := dashboardWith(t, row("a"), row("b"), row("c"))
		h.list.SetSelectedInstance(2)
		otherWriter(t, row("a"), row("b"))
		require.True(t, h.reloadStored())
		assert.Equal(t, "b", selectedTitle(h))
	})
	t.Run("at the top", func(t *testing.T) {
		h := dashboardWith(t, row("a"), row("b"))
		otherWriter(t, row("b"))
		require.True(t, h.reloadStored())
		assert.Equal(t, "b", selectedTitle(h))
	})
	t.Run("the last one", func(t *testing.T) {
		h := dashboardWith(t, row("a"))
		otherWriter(t)
		require.True(t, h.reloadStored())
		assert.Empty(t, titlesInList(h))
		assert.Nil(t, h.list.GetSelectedInstance())
		assert.NotPanics(t, func() { _ = h.list.String() })
	})
}

// An agent the user is attached to is not taken away under them: it goes when they
// detach.
func TestReloadRemovedWhileAttached(t *testing.T) {
	h := dashboardWith(t, row("a"), row("b"))
	b := h.findInstance("b")
	h.list.SetSelectedInstance(1)
	h.attached = b

	otherWriter(t, row("a"))
	h.reloadStored()
	assert.Equal(t, []string{"a", "b"}, titlesInList(h), "still there while attached")
	assert.Same(t, b, h.list.GetSelectedInstance())

	h.afterAttach() // the user detaches
	require.True(t, h.reloadStored(), "it is looked at again, though the file has not changed since")
	assert.Equal(t, []string{"a"}, titlesInList(h))
	assert.Equal(t, "a", selectedTitle(h))
}

func TestReloadChangedWhileAttachedWaitsForTheDetach(t *testing.T) {
	h := dashboardWith(t, row("a"))
	a := h.findInstance("a")
	h.attached = a

	moved := row("a")
	moved.Worktree.WorktreePath = "/seat2/wt/a"
	otherWriter(t, moved)
	h.reloadStored()
	assert.Same(t, a, h.findInstance("a"))

	h.afterAttach()
	require.True(t, h.reloadStored())
	assert.Equal(t, "/seat2/wt/a", h.findInstance("a").GetWorktreePath())
}

// What an agent's stored state says shows: moved to another worktree elsewhere.
func TestReloadChangedElsewhereShowsTheStoredState(t *testing.T) {
	h := dashboardWith(t, row("a"), row("b"))
	h.list.SetSelectedInstance(1)
	before := h.findInstance("b")

	moved := row("b")
	moved.Worktree.WorktreePath = "/seat2/wt/b"
	otherWriter(t, row("a"), moved)
	require.True(t, h.reloadStored())

	after := h.findInstance("b")
	assert.NotSame(t, before, after)
	assert.Equal(t, "/seat2/wt/b", after.GetWorktreePath())
	assert.Same(t, after, h.list.GetSelectedInstance(), "still selected, and still in its place")
	assert.Equal(t, []string{"a", "b"}, titlesInList(h))
}

// The dashboard's own saves change the state file and must not cause a reload.
func TestReloadIgnoresTheDashboardsOwnSaves(t *testing.T) {
	h := dashboardWith(t, row("a"), row("b"))
	a, b := h.findInstance("a"), h.findInstance("b")

	a.Height, a.Width = 40, 150
	require.NoError(t, h.storage.SyncInstances(h.list.GetInstances()))
	require.NoError(t, h.storage.UpdateInstance(b))
	require.True(t, h.list.MoveDown())
	require.NoError(t, h.storage.SyncInstances(h.list.GetInstances()))

	assert.False(t, h.reloadStored())
	assert.Same(t, a, h.findInstance("a"), "the agents were not rebuilt")
	assert.Same(t, b, h.findInstance("b"))
	assert.False(t, h.reloadStored())
}

// A reload while the user is typing a name, or under an overlay, leaves the list
// alone, and happens afterwards.
func TestReloadWaitsForAQuietDashboard(t *testing.T) {
	h := dashboardWith(t, row("a"))
	for _, st := range []state{stateNew, statePrompt, stateHelp, stateConfirm} {
		h.state = st
		otherWriter(t, row("a"), row("b"))
		assert.False(t, h.reloadStored(), "state %d", st)
		assert.Equal(t, []string{"a"}, titlesInList(h))
		h.state = stateDefault
		require.True(t, h.reloadStored(), "state %d, once it is quiet", st)
		assert.Equal(t, []string{"a", "b"}, titlesInList(h))
		otherWriter(t, row("a"))
		require.True(t, h.reloadStored())
	}
}

// Selection and scroll position survive a reload, in a list longer than its pane.
func TestReloadKeepsSelectionAndScroll(t *testing.T) {
	var rows []session.InstanceData
	for i := 1; i <= 30; i++ {
		rows = append(rows, rowN(i))
	}
	h := dashboardWith(t, rows...)
	h.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 200, Height: 40}) // 15 agents fit
	h.list.SetSelectedInstance(20)
	selected := h.list.GetSelectedInstance()
	before := h.list.String()
	require.Contains(t, before, "agent-21")
	require.NotContains(t, before, "agent-01", "scrolled: the top agents are out of view")

	// Two agents added, one above and one below the window removed.
	rows = append(rows, rowN(31), rowN(32))
	rows = append(rows[:2], rows[3:]...) // agent-03 removed
	otherWriter(t, rows...)
	require.True(t, h.reloadStored())

	assert.Same(t, selected, h.list.GetSelectedInstance())
	after := h.list.String()
	assert.Contains(t, after, "agent-21", "the selected agent is still in view")
	assert.NotContains(t, after, "agent-01", "the list did not jump back to the top")
	assert.Contains(t, after, "↑", "still scrolled")
	assert.NotContains(t, titlesInList(h), "agent-03")
	assert.Len(t, h.list.GetInstances(), 31)
}

// Agents that did not change are the same objects after a reload, so what hangs on
// them (the Preview's scroll mode follows the instance) survives.
func TestReloadLeavesUnchangedAgentsAlone(t *testing.T) {
	h := dashboardWith(t, row("a"), row("b"), row("c"))
	a, b, c := h.findInstance("a"), h.findInstance("b"), h.findInstance("c")

	otherWriter(t, row("a"), row("b"), row("c"), row("d"))
	require.True(t, h.reloadStored())
	assert.Same(t, a, h.findInstance("a"))
	assert.Same(t, b, h.findInstance("b"))
	assert.Same(t, c, h.findInstance("c"))
}

// The agent the dashboard is creating itself has a reservation in the stored list and
// is not started, and Loading, until the end: the tick that lands then must not add the
// reservation as a second row of that name.
func TestReloadDuringTheDashboardsOwnCreation(t *testing.T) {
	h := dashboardWith(t, row("a"))
	creating, err := session.NewInstance(session.InstanceOptions{Title: "b", Path: "/repo", Program: "claude"})
	require.NoError(t, err)
	creating.SetStatus(session.Loading)
	h.list.AddInstance(creating)()

	reservation := row("b")
	reservation.CreatedAt = creating.CreatedAt
	reservation.Creating = true
	require.NoError(t, h.storage.InsertInstanceData(reservation, 0)) // StartNewInstance, step 1

	for i := 0; i < 3; i++ { // the ticks that land while it is being created
		assert.False(t, h.reloadStored(), "tick %d", i)
		assert.Equal(t, []string{"a", "b"}, titlesInList(h), "no second row of that name, tick %d", i)
	}
	assert.Same(t, creating, h.list.GetInstances()[1])
}

func TestStoreTickKeepsTicking(t *testing.T) {
	h := dashboardWith(t, row("a"))
	_, cmd := h.Update(storeTickMsg{})
	require.NotNil(t, cmd, "the next check is scheduled")

	otherWriter(t, row("a"), row("b"))
	_, cmd = h.Update(storeTickMsg{})
	require.NotNil(t, cmd)
	assert.Equal(t, []string{"a", "b"}, titlesInList(h))
}
