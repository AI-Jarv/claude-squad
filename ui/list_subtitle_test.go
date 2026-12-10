package ui

import (
	"claude-squad/session"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func subtitleOf(t *testing.T, l *List, branch string) string {
	t.Helper()
	l.items[0].Branch = branch
	l.SetSize(100, 30)
	lines := strings.Split(l.String(), "\n")
	for i, line := range lines {
		if strings.Contains(line, "agent") && i+1 < len(lines) {
			return lines[i+1]
		}
	}
	t.Fatal("no title row")
	return ""
}

func TestSubtitleHasNoBranchGlyphAndTheConfiguredPrefixIsCut(t *testing.T) {
	l := newTestList("agent")
	l.SetBranchPrefix("istall/")
	sub := subtitleOf(t, l, "istall/claude-squad-builder")
	require.Contains(t, sub, "claude-squad-builder")
	require.NotContains(t, sub, "istall/")
	require.NotContains(t, sub, "Ꮧ")
	require.NotContains(t, sub, "-claude", "no dash in front of the branch")
}

func TestSubtitleKeepsABranchWithoutThePrefix(t *testing.T) {
	l := newTestList("agent")
	l.SetBranchPrefix("istall/")
	require.Contains(t, subtitleOf(t, l, "other/feature"), "other/feature")

	// No prefix configured: nothing is cut.
	l = newTestList("agent")
	require.Contains(t, subtitleOf(t, l, "istall/x"), "istall/x")
}

// Cutting the prefix is display only.
func TestPrefixCutLeavesTheBranchAlone(t *testing.T) {
	l := newTestList("agent")
	l.SetBranchPrefix("istall/")
	_ = subtitleOf(t, l, "istall/x")
	require.Equal(t, "istall/x", l.items[0].Branch)
}

// The width the glyph and dash used to take goes to the branch.
func TestSubtitleUsesTheFreedWidth(t *testing.T) {
	l := newTestList("agent")
	l.SetSize(40, 30)
	// The row is AdjustPreviewWidth(40) wide: the number prefix and one space come off.
	room := l.renderer.width - len(" 1. ") - 1
	branch := strings.Repeat("b", room)
	l.items[0].Branch = branch
	require.Contains(t, l.String(), branch, "a branch that exactly fits is not cut")

	l.items[0].Branch = branch + "b"
	out := l.String()
	require.NotContains(t, out, branch+"b")
	// An over-long branch is cut to room-3 cells in all, ellipsis included.
	require.Contains(t, out, strings.Repeat("b", room-6)+"...")
}

func TestWaitingAgentHasItsOwnMarker(t *testing.T) {
	l := newTestList("agent")
	l.SetSize(100, 30)
	marker := func(s session.Status) string {
		l.items[0].SetStatus(s)
		for _, line := range strings.Split(l.String(), "\n") {
			if strings.Contains(line, "agent") {
				return line
			}
		}
		t.Fatal("no title row")
		return ""
	}
	require.Contains(t, marker(session.Waiting), strings.TrimSpace(waitingIcon))
	require.NotContains(t, marker(session.Waiting), strings.TrimSpace(readyIcon))
	require.Contains(t, marker(session.Ready), strings.TrimSpace(readyIcon))
	require.NotContains(t, marker(session.Ready), strings.TrimSpace(waitingIcon))
	require.NotEqual(t, waitingStyle.GetForeground(), readyStyle.GetForeground(), "its own colour")
}
