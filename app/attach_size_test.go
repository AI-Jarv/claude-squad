package app

import (
	"claude-squad/config"
	"claude-squad/ui"
	"context"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"
)

func newSizedHome(t *testing.T) *home {
	t.Helper()
	h := &home{
		ctx:          context.Background(),
		state:        stateDefault,
		appConfig:    config.DefaultConfig(),
		menu:         ui.NewMenu(),
		tabbedWindow: ui.NewTabbedWindow(ui.NewPreviewPane(), ui.NewDiffPane(), ui.NewTerminalPane()),
		errBox:       ui.NewErrBox(),
	}
	h.list = ui.NewList(&h.spinner, false)
	return h
}

// Every window size event is remembered: bubbletea reports none when an attach ends,
// so this is what the sizes are put back from.
func TestWindowSizeIsRemembered(t *testing.T) {
	h := newSizedHome(t)
	h.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 200, Height: 50})
	require.Equal(t, tea.WindowSizeMsg{Width: 200, Height: 50}, h.lastWindowSize)
	h.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 150, Height: 40})
	require.Equal(t, tea.WindowSizeMsg{Width: 150, Height: 40}, h.lastWindowSize)
}

// When an attach returns, the sizes are those of the last window size event, at once:
// not after a later event that may never come.
func TestAfterAttachRestoresSizesSynchronously(t *testing.T) {
	h := newSizedHome(t)
	h.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 200, Height: 50})
	wantW, wantH := h.tabbedWindow.GetPreviewSize()
	require.NotZero(t, wantW)
	require.NotZero(t, wantH)

	// Something else changed the pane's size while the attach ran.
	h.tabbedWindow.SetSize(40, 10)
	gotW, gotH := h.tabbedWindow.GetPreviewSize()
	require.NotEqual(t, []int{wantW, wantH}, []int{gotW, gotH})

	h.state = stateHelp
	h.afterAttach()

	gotW, gotH = h.tabbedWindow.GetPreviewSize()
	require.Equal(t, []int{wantW, wantH}, []int{gotW, gotH})
	require.Equal(t, stateDefault, h.state)
}

func TestAfterAttachWithoutAKnownSizeChangesNothing(t *testing.T) {
	h := newSizedHome(t)
	require.NotPanics(t, h.afterAttach)
	w, hgt := h.tabbedWindow.GetPreviewSize()
	require.Zero(t, w)
	require.Zero(t, hgt)
}
