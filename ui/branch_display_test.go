package ui

import (
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
	"github.com/stretchr/testify/require"
)

func TestDisplayBranch(t *testing.T) {
	require.Equal(t, "istorey-codex", displayBranch("istall/istorey-codex", "istall/"))
	require.Equal(t, "other/x", displayBranch("other/x", "istall/"), "another prefix is kept")
	require.Equal(t, "istall/x", displayBranch("istall/x", ""), "no prefix configured")
	require.Equal(t, "istall/", displayBranch("istall/", "istall/"), "never shows an empty branch")
}

// The branch line uses the columns the icon and prefix used to take, and is never wider than the row.
func TestBranchLineUsesFreedWidth(t *testing.T) {
	l := newTestList("a")
	l.SetSize(40, 30)
	l.SetBranchPrefix("istall/")
	long := strings.Repeat("b", 200)
	l.items[0].Branch = "istall/" + long
	out := l.renderer.Render(l.items[0], 1, false, false)
	rows := strings.Split(out, "\n")
	require.Len(t, rows, 2)
	branchRow := rows[1]
	require.NotContains(t, branchRow, "istall/")
	shown := strings.Count(branchRow, "b")
	require.Equal(t, l.renderer.width-len(" 1. ")-1-3, shown, "branch fills the row less prefix, one space and the ellipsis")
	require.LessOrEqual(t, runewidth.StringWidth(branchRow), l.renderer.width+2)
}
