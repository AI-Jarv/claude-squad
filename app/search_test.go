package app

import (
	"claude-squad/config"
	"claude-squad/log"
	"claude-squad/session"
	"claude-squad/ui"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"
)

func searchHome(t *testing.T, titles ...string) *home {
	t.Helper()
	log.Initialize(false)
	t.Cleanup(log.Close)
	// No project list unless a test sets one: "n" must not read the real one.
	t.Setenv("SQUAD_PROJECTS", filepath.Join(t.TempDir(), "none.tsv"))
	h := &home{
		ctx:          context.Background(),
		spinner:      spinner.New(spinner.WithSpinner(spinner.MiniDot)),
		menu:         ui.NewMenu(),
		tabbedWindow: ui.NewTabbedWindow(ui.NewPreviewPane(), ui.NewDiffPane(), ui.NewTerminalPane()),
		errBox:       ui.NewErrBox(),
		appConfig:    config.DefaultConfig(),
		state:        stateDefault,
	}
	h.list = ui.NewList(&h.spinner, false)
	h.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 120, Height: 50})
	for _, title := range titles {
		inst, err := session.NewInstance(session.InstanceOptions{Title: title, Path: ".", Program: "echo"})
		require.NoError(t, err)
		h.list.AddInstance(inst)
	}
	return h
}

// press sends a key to the dashboard, skipping the menu's highlight round trip.
func searchPress(h *home, msg tea.KeyMsg) tea.Cmd {
	h.keySent = true
	_, cmd := h.handleKeyPress(msg)
	return cmd
}

func typeText(h *home, s string) {
	for _, r := range s {
		searchPress(h, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

func searchSelected(h *home) string {
	if s := h.list.GetSelectedInstance(); s != nil {
		return s.Title
	}
	return "<none>"
}

var (
	slash = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}}
	enter = tea.KeyMsg{Type: tea.KeyEnter}
	esc   = tea.KeyMsg{Type: tea.KeyEsc}
)

func TestSearchNarrowsAsYouTypeAndEnterKeepsTheFilter(t *testing.T) {
	h := searchHome(t, "parking PM", "iStorey PM", "other", "iStorey Codex")
	searchPress(h, slash)
	require.Equal(t, stateSearch, h.state)
	require.True(t, h.list.Searching())

	typeText(h, "iStor")
	require.Equal(t, "iStor", h.list.Filter())
	require.Equal(t, 2, h.list.VisibleCount())
	require.Equal(t, "iStorey PM", searchSelected(h), "the first match is selected")

	typeText(h, "ey c")
	require.Equal(t, 1, h.list.VisibleCount(), "case does not matter, and a space is typed")
	require.Equal(t, "iStorey Codex", searchSelected(h))

	searchPress(h, tea.KeyMsg{Type: tea.KeyBackspace})
	searchPress(h, tea.KeyMsg{Type: tea.KeyBackspace})
	require.Equal(t, "iStorey", h.list.Filter())
	require.Equal(t, 2, h.list.VisibleCount())

	searchPress(h, enter)
	require.Equal(t, stateDefault, h.state)
	require.False(t, h.list.Searching())
	require.Equal(t, "iStorey", h.list.Filter(), "enter keeps the filter")
	require.Contains(t, h.list.String(), "filter: iStorey (2 of 4)")

	// The ordinary keys now work on the narrowed list.
	// The selection stayed on Codex while the filter widened, since it still matched.
	require.Equal(t, "iStorey Codex", searchSelected(h))
	searchPress(h, tea.KeyMsg{Type: tea.KeyDown})
	require.Equal(t, "iStorey PM", searchSelected(h), "wraps among the matches")
	searchPress(h, tea.KeyMsg{Type: tea.KeyDown})
	require.Equal(t, "iStorey Codex", searchSelected(h))
}

func TestSearchEscClearsInTheBoxAndOutsideIt(t *testing.T) {
	h := searchHome(t, "a1", "b1", "a2")

	searchPress(h, slash)
	typeText(h, "a")
	searchPress(h, esc)
	require.Equal(t, stateDefault, h.state)
	require.Equal(t, "", h.list.Filter())
	require.Equal(t, 3, h.list.VisibleCount())

	// With the filter kept by Enter, Esc clears it.
	searchPress(h, slash)
	typeText(h, "b")
	searchPress(h, enter)
	require.Equal(t, 1, h.list.VisibleCount())
	searchPress(h, esc)
	require.Equal(t, "", h.list.Filter())
	require.Equal(t, 3, h.list.VisibleCount())
	require.Equal(t, "b1", searchSelected(h), "the agent that was selected stays selected")

	// "/" then Enter with nothing typed clears it as well.
	searchPress(h, slash)
	typeText(h, "a")
	searchPress(h, enter)
	searchPress(h, slash)
	require.Equal(t, 3, h.list.VisibleCount(), "a new search starts empty")
	searchPress(h, enter)
	require.Equal(t, stateDefault, h.state)
	require.Equal(t, "", h.list.Filter())
	require.NotContains(t, h.list.String(), "filter:")
}

func TestSearchWithNoMatchSaysSoAndActsOnNothing(t *testing.T) {
	h := searchHome(t, "a1", "b1")
	searchPress(h, slash)
	typeText(h, "zzz")
	require.Equal(t, "<none>", searchSelected(h))
	require.Contains(t, h.list.String(), `No agents match "zzz"`)
	searchPress(h, enter)

	// None of these may panic or reach a hidden agent.
	for _, k := range []string{"D", "p", "c", "r", "o", "J", "K", "j", "k"} {
		require.NotPanics(t, func() {
			searchPress(h, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
		}, k)
		require.Equal(t, stateDefault, h.state, "key %s opened something for a hidden agent", k)
	}
	searchPress(h, enter)
	require.Equal(t, stateDefault, h.state)
	require.Equal(t, 2, h.list.NumInstances(), "nothing was removed")

	searchPress(h, esc)
	require.Equal(t, "a1", searchSelected(h))
}

// An action is taken on the agent that is drawn as selected: the confirmation names it.
func TestActionsActOnTheVisibleSelection(t *testing.T) {
	h := searchHome(t, "iStorey PM", "other", "iStorey Codex")
	// The selection starts on the first agent; the filter moves it to a match.
	searchPress(h, slash)
	typeText(h, "codex")
	searchPress(h, enter)
	require.Equal(t, "iStorey Codex", searchSelected(h))

	searchPress(h, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	require.Equal(t, stateConfirm, h.state)
	view := h.confirmationOverlay.Render()
	require.Contains(t, view, "iStorey Codex")
	require.NotContains(t, view, "iStorey PM")
	require.NotContains(t, view, "other")
}

func TestActionAfterNavigatingInTheFilteredListUsesWhatIsSelected(t *testing.T) {
	h := searchHome(t, "iStorey PM", "other", "iStorey Codex")
	searchPress(h, slash)
	typeText(h, "istorey")
	searchPress(h, enter)
	searchPress(h, tea.KeyMsg{Type: tea.KeyDown})
	require.Equal(t, "iStorey Codex", searchSelected(h), "down skips the hidden agent")
	searchPress(h, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	require.Contains(t, h.confirmationOverlay.Render(), "iStorey Codex")
}

// A new agent has no name, so a filter would hide it: starting one clears the filter.
func TestNewAgentClearsTheFilter(t *testing.T) {
	h := searchHome(t, "a1", "b1")
	searchPress(h, slash)
	typeText(h, "a")
	searchPress(h, enter)
	require.Equal(t, 1, h.list.VisibleCount())
	searchPress(h, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	require.Equal(t, stateNew, h.state)
	require.Equal(t, "", h.list.Filter())
	require.Equal(t, 3, h.list.VisibleCount())
	require.Equal(t, "", searchSelected(h), "the new, unnamed agent is the selected one")
}

// With the project picker, the filter is cleared once a project is chosen and the new
// agent is made, and the picker works as it did.
func TestNewAgentThroughTheProjectPickerClearsTheFilter(t *testing.T) {
	h := searchHome(t, "a1", "b1")
	repo, err := os.Getwd()
	require.NoError(t, err)
	list := filepath.Join(t.TempDir(), "projects.tsv")
	require.NoError(t, os.WriteFile(list, []byte("Alpha\t"+repo+"\t/x\tl\n"), 0o644))
	t.Setenv("SQUAD_PROJECTS", list)

	searchPress(h, slash)
	typeText(h, "a")
	searchPress(h, enter)
	require.Equal(t, 1, h.list.VisibleCount())
	searchPress(h, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	require.Equal(t, stateProject, h.state, "the picker opens first")
	searchPress(h, enter)
	require.Equal(t, stateNew, h.state)
	require.Equal(t, "", h.list.Filter())
	require.Equal(t, 3, h.list.VisibleCount())
}

// An agent that failed to start is removed by itself, not by whichever row a filter has
// selected since.
func TestFailedStartRemovesThatAgentNotTheSelection(t *testing.T) {
	h := searchHome(t, "starting", "keep-b", "keep-c")
	failing := h.list.GetInstances()[0]
	searchPress(h, slash)
	typeText(h, "keep")
	searchPress(h, enter)
	require.Equal(t, "keep-b", searchSelected(h))

	h.Update(instanceStartDoneMsg{instance: failing, err: errors.New("boom")})
	var left []string
	for _, i := range h.list.GetInstances() {
		left = append(left, i.Title)
	}
	require.Equal(t, []string{"keep-b", "keep-c"}, left)
	require.Equal(t, "keep-b", searchSelected(h))
}

func TestSearchIsInTheMenuAndHelp(t *testing.T) {
	require.Contains(t, ui.NewMenu().String(), "search")
	require.Contains(t, helpTypeGeneral{}.toContent(), "Search")
}
