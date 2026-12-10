package ui

import (
	"claude-squad/cmd/cmd_test"
	"claude-squad/session"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// previewInstance starts an instance whose tmux, a mock, shows screen, and whose
// scrollback (capture-pane -S -) is history.
func previewInstance(t *testing.T, screen, history string) *session.Instance {
	t.Helper()
	created := false
	cmdExec := cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			s := cmd.String()
			if strings.Contains(s, "has-session") && !created {
				return fmt.Errorf("session does not exist")
			}
			if strings.Contains(s, "new-session") {
				created = true
			}
			return nil
		},
		OutputFunc: func(cmd *exec.Cmd) ([]byte, error) {
			s := cmd.String()
			if strings.Contains(s, "capture-pane") {
				if strings.Contains(s, "-S -") {
					return []byte(history), nil
				}
				return []byte(screen), nil
			}
			return []byte(""), nil
		},
	}
	setup := setupTestEnvironment(t, cmdExec)
	t.Cleanup(setup.cleanupFn)
	return setup.instance
}

func numbered(n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
	}
	return strings.Join(lines, "\n") + "\n"
}

// A wheel turned down while the preview is live must not freeze it: this was the way
// the pane got stuck, on the first few lines, on every session.
func TestScrollDownFromLiveDoesNotEnterScrollMode(t *testing.T) {
	inst := previewInstance(t, "live\n", numbered(100))
	p := NewPreviewPane()
	p.SetSize(80, 20)
	require.NoError(t, p.UpdateContent(inst))

	require.NoError(t, p.ScrollDown(inst))
	require.False(t, p.IsScrolling())
	require.Contains(t, p.String(), "live")
}

// With no history above the screen, a wheel turned up has nothing to show: the pane
// stays live rather than freezing on what it already displays.
func TestScrollUpWithoutScrollbackStaysLive(t *testing.T) {
	inst := previewInstance(t, "live\n", numbered(5))
	p := NewPreviewPane()
	p.SetSize(80, 20)
	require.NoError(t, p.UpdateContent(inst))

	require.NoError(t, p.ScrollUp(inst))
	require.False(t, p.IsScrolling())
	require.Contains(t, p.String(), "live")
}

func TestScrollUpThenDownToBottomExitsScrollMode(t *testing.T) {
	inst := previewInstance(t, "live\n", numbered(100))
	p := NewPreviewPane()
	p.SetSize(80, 20)
	require.NoError(t, p.UpdateContent(inst))

	require.NoError(t, p.ScrollUp(inst))
	require.True(t, p.IsScrolling())
	require.False(t, p.viewport.AtBottom(), "the first notch already moves the view")
	require.NoError(t, p.ScrollUp(inst))
	require.NoError(t, p.ScrollUp(inst))
	require.True(t, p.IsScrolling())
	require.Contains(t, p.String(), "SCROLL MODE", "the pane says it is frozen")

	// Three notches up (the first entered scroll mode and moved one line): three down.
	require.NoError(t, p.ScrollDown(inst))
	require.True(t, p.IsScrolling())
	require.NoError(t, p.ScrollDown(inst))
	require.True(t, p.IsScrolling())
	require.NoError(t, p.ScrollDown(inst))
	require.False(t, p.IsScrolling(), "back at the bottom the pane is live again")
	require.NotContains(t, p.String(), "SCROLL MODE")
}

func TestScrollModeEndsWhenAnotherInstanceIsShown(t *testing.T) {
	a := previewInstance(t, "screen of a\n", numbered(100))
	b := previewInstance(t, "screen of b\n", numbered(100))
	p := NewPreviewPane()
	p.SetSize(80, 20)
	require.NoError(t, p.UpdateContent(a))
	require.NoError(t, p.ScrollUp(a))
	require.True(t, p.IsScrolling())

	// The selection moves to b: its live screen is shown, not a's snapshot.
	require.NoError(t, p.UpdateContent(b))
	require.False(t, p.IsScrolling())
	require.Contains(t, p.String(), "screen of b")
	require.NotContains(t, p.String(), "line ")
}

func TestScrollModeEndsWhenNothingIsSelected(t *testing.T) {
	a := previewInstance(t, "screen of a\n", numbered(100))
	p := NewPreviewPane()
	p.SetSize(80, 20)
	require.NoError(t, p.UpdateContent(a))
	require.NoError(t, p.ScrollUp(a))

	require.NoError(t, p.UpdateContent(nil))
	require.False(t, p.IsScrolling())
}

func TestScrollModeKeepsItsSnapshotWhileSelected(t *testing.T) {
	a := previewInstance(t, "screen of a\n", numbered(100))
	p := NewPreviewPane()
	p.SetSize(80, 20)
	require.NoError(t, p.UpdateContent(a))
	require.NoError(t, p.ScrollUp(a))
	// The 100 ms tick keeps calling UpdateContent; it must not unfreeze the view.
	require.NoError(t, p.UpdateContent(a))
	require.True(t, p.IsScrolling())
}

func TestTabToggleLeavesPreviewScrollMode(t *testing.T) {
	a := previewInstance(t, "screen of a\n", numbered(100))
	w := NewTabbedWindow(NewPreviewPane(), NewDiffPane(), NewTerminalPane())
	w.SetSize(120, 40)
	w.SetInstance(a)
	require.NoError(t, w.UpdatePreview(a))
	w.ScrollUp()
	require.True(t, w.IsPreviewInScrollMode())

	w.Toggle()
	require.False(t, w.IsPreviewInScrollMode())
}

func TestExitPreviewScrollWorksFromAnyTab(t *testing.T) {
	a := previewInstance(t, "screen of a\n", numbered(100))
	w := NewTabbedWindow(NewPreviewPane(), NewDiffPane(), NewTerminalPane())
	w.SetSize(120, 40)
	w.SetInstance(a)
	require.NoError(t, w.UpdatePreview(a))
	w.ScrollUp()
	require.True(t, w.IsPreviewInScrollMode())

	w.ExitPreviewScroll()
	require.False(t, w.IsPreviewInScrollMode())
}

func rows(s string) []string { return strings.Split(s, "\n") }

// The scroll indicator is one row at any width: wrapped to two rows it made the pane
// taller than its box.
func TestScrollModeIsExactlyPaneHeightAtAnyWidth(t *testing.T) {
	inst := previewInstance(t, "live\n", numbered(100))
	for _, w := range []int{10, 40, 60, 73, 76, 80, 120} {
		p := NewPreviewPane()
		p.SetSize(w, 20)
		require.NoError(t, p.UpdateContent(inst))
		require.NoError(t, p.ScrollUp(inst))
		require.True(t, p.IsScrolling())
		require.Len(t, rows(p.String()), 20, "width %d", w)
	}
}

func TestRenderLiveStripsColonParameterEscapes(t *testing.T) {
	// A blank row in colon-separated truecolor SGR is still blank.
	blank := "\x1b[38:2::100:100:100m   \x1b[0m"
	got := rows(renderLive("a\nprompt>\n"+blank+"\n", 80, 2))
	require.Equal(t, []string{"a", "prompt>"}, got)
}

func TestRenderLiveKeepsTheBottomRows(t *testing.T) {
	out := renderLive(numbered(50), 80, 10)
	got := rows(out)
	require.Len(t, got, 10)
	require.Equal(t, "line 41", got[0])
	require.Equal(t, "line 50", got[9], "the newest row, where the prompt is, is kept")
}

func TestRenderLiveDropsTrailingBlankRows(t *testing.T) {
	// A capture ends with a newline and with the empty rows under the cursor.
	text := "one\ntwo\nprompt>\n\n\n   \n\n"
	got := rows(renderLive(text, 80, 4))
	require.Equal(t, []string{"one", "two", "prompt>", ""}, got, "padded after the content, not before")

	got = rows(renderLive(text, 80, 3))
	require.Equal(t, []string{"one", "two", "prompt>"}, got)

	got = rows(renderLive("a\nb\nc\nprompt>\n\n\n\n\n", 80, 3))
	require.Equal(t, []string{"b", "c", "prompt>"}, got, "blank rows under the prompt do not push it out")
}

func TestRenderLiveTruncatesWideLinesInsteadOfWrapping(t *testing.T) {
	wide := strings.Repeat("x", 200)
	out := renderLive("first\n"+wide+"\nlast\n", 40, 10)
	got := rows(out)
	require.Len(t, got, 10, "a wide line is one row, not several")
	require.Equal(t, strings.Repeat("x", 40), got[1])
	require.Equal(t, "last", got[2])
}

func TestRenderLiveCountsEscapeSequencesAsZeroWidth(t *testing.T) {
	line := "\x1b[31m" + strings.Repeat("y", 30) + "\x1b[0m"
	got := rows(renderLive(line+"\n", 40, 3))
	require.Equal(t, line, got[0], "a line that fits is left as it is, colour codes included")
}

func TestRenderLiveHeightAlwaysExact(t *testing.T) {
	for _, h := range []int{1, 5, 30} {
		for _, text := range []string{"", "\n", "a\n", numbered(100)} {
			require.Len(t, rows(renderLive(text, 80, h)), h)
		}
	}
	require.Equal(t, "", renderLive("x", 80, 0))
}

// String() of a live pane is exactly as tall as the pane, however long the capture.
func TestPreviewStringHeightMatchesPane(t *testing.T) {
	a := previewInstance(t, numbered(200), numbered(200))
	p := NewPreviewPane()
	p.SetSize(80, 25)
	require.NoError(t, p.UpdateContent(a))
	out := p.String()
	require.Len(t, rows(out), 25)
	require.Contains(t, out, "line 200")
	require.NotContains(t, out, "line 1\n")
	require.NotContains(t, out, "...")
}
