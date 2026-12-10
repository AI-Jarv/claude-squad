package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func agentTitles(n int) []string {
	titles := make([]string, n)
	for i := range titles {
		titles[i] = fmt.Sprintf("agent-%02d", i+1)
	}
	return titles
}

// sizedList is a list of n agents drawn in a pane of the given height.
func sizedList(n, height int) *List {
	l := newTestList(agentTitles(n)...)
	l.SetSize(100, height)
	return l
}

func shows(out string, idx int) bool { return strings.Contains(out, fmt.Sprintf("agent-%02d", idx+1)) }

// shownRange returns the first and last agent drawn, and how many.
func shownRange(out string, n int) (first, last, count int) {
	first, last = -1, -1
	for i := 0; i < n; i++ {
		if shows(out, i) {
			if first < 0 {
				first = i
			}
			last = i
			count++
		}
	}
	return
}

func TestListAgentsTakeTwoRowsWithNoGap(t *testing.T) {
	l := sizedList(3, 30)
	l.SetBranchPrefix("istall/")
	for i, inst := range l.items {
		inst.Branch = fmt.Sprintf("istall/br-%02d", i+1)
	}
	lines := strings.Split(l.String(), "\n")
	var at []int
	for i, line := range lines {
		for a := 1; a <= 3; a++ {
			if strings.Contains(line, fmt.Sprintf("agent-%02d", a)) {
				at = append(at, i)
			}
		}
	}
	require.Len(t, at, 3)
	require.Equal(t, 2, at[1]-at[0], "the next agent starts two rows on: title, branch")
	require.Equal(t, 2, at[2]-at[1])
	require.Contains(t, lines[at[0]+1], "br-01", "the second row is the branch")
	require.NotContains(t, lines[at[0]+1], "istall/", "the branch prefix is left off")
	require.NotContains(t, lines[at[0]+1], "\u13a0", "no branch icon")
	require.NotContains(t, lines[at[0]+1], "\u13d7", "no branch icon")
}

func TestListThatFitsShowsAllAndNoMoreLines(t *testing.T) {
	l := sizedList(5, 30)
	out := l.String()
	_, _, count := shownRange(out, 5)
	require.Equal(t, 5, count)
	require.NotContains(t, out, "more")
	require.Equal(t, 0, l.offset)
}

func TestListWithMoreAgentsThanRowsSelectionAtTop(t *testing.T) {
	l := sizedList(25, 24) // 20 rows of agents, 2 for the "more" lines: 9 agents
	out := l.String()
	first, last, count := shownRange(out, 25)
	require.Equal(t, 0, first)
	require.Equal(t, 8, last)
	require.Equal(t, 9, count)
	require.NotContains(t, out, "↑")
	require.Contains(t, out, "↓ 16 more")
}

func TestListSelectionInTheMiddleScrollsBothWays(t *testing.T) {
	l := sizedList(25, 24)
	l.SetSelectedInstance(12)
	out := l.String()
	require.True(t, shows(out, 12), "the selected agent is drawn")
	first, last, count := shownRange(out, 25)
	require.Equal(t, 9, count)
	require.Contains(t, out, fmt.Sprintf("↑ %d more", first))
	require.Contains(t, out, fmt.Sprintf("↓ %d more", 25-1-last))
}

func TestListSelectionAtTheBottom(t *testing.T) {
	l := sizedList(25, 24)
	l.SetSelectedInstance(24)
	out := l.String()
	first, last, count := shownRange(out, 25)
	require.Equal(t, 24, last)
	require.Equal(t, 9, count)
	require.Equal(t, 16, first)
	require.Contains(t, out, "↑ 16 more")
	require.NotContains(t, out, "↓")
}

// Moving the selection one row at a time, in either direction and across the wrap
// from the last agent to the first, never leaves it out of view.
func TestListSelectionStaysVisibleWhileMoving(t *testing.T) {
	l := sizedList(25, 24)
	for step := 0; step < 60; step++ {
		l.Down()
		require.True(t, shows(l.String(), l.selectedIdx), "down, step %d, selected %d", step, l.selectedIdx)
	}
	for step := 0; step < 60; step++ {
		l.Up()
		require.True(t, shows(l.String(), l.selectedIdx), "up, step %d, selected %d", step, l.selectedIdx)
	}
}

func TestListWrapFromBottomScrollsBackToTop(t *testing.T) {
	l := sizedList(25, 24)
	l.SetSelectedInstance(24)
	_ = l.String()
	l.Down() // wraps to the first
	out := l.String()
	require.True(t, shows(out, 0))
	require.Equal(t, 0, l.offset)
	require.NotContains(t, out, "↑")
}

func TestListScrollsOneAgentAtATime(t *testing.T) {
	l := sizedList(25, 24)
	for i := 0; i < 8; i++ {
		l.Down()
	}
	_ = l.String()
	require.Equal(t, 0, l.offset, "the ninth agent is the last that fits")
	l.Down()
	_ = l.String()
	require.Equal(t, 1, l.offset, "one more and the list scrolls by one")
}

func TestListResizeKeepsTheSelectionVisible(t *testing.T) {
	l := sizedList(25, 40)
	l.SetSelectedInstance(18)
	require.True(t, shows(l.String(), 18))

	l.SetSize(100, 12) // 8 rows of agents, 2 for the "more" lines: 3 agents
	out := l.String()
	require.True(t, shows(out, 18), "after shrinking")
	_, _, count := shownRange(out, 25)
	require.Equal(t, 3, count)

	l.SetSize(100, 60)
	require.True(t, shows(l.String(), 18), "after growing")

	l.SetSize(100, 200) // everything fits again
	out = l.String()
	_, _, count = shownRange(out, 25)
	require.Equal(t, 25, count)
	require.NotContains(t, out, "more")
}

func TestListNeverDrawsMoreRowsThanItsHeight(t *testing.T) {
	// 8 rows is the least that holds the header, the two "more" lines and one agent.
	for _, h := range []int{8, 9, 10, 24, 41} {
		for _, n := range []int{1, 5, 30, 100} {
			l := sizedList(n, h)
			l.SetSelectedInstance(n - 1)
			rows := strings.Count(l.String(), "\n") + 1
			require.Equal(t, h, rows, "height %d, %d agents", h, n)
		}
	}
}

// A title wider than the list is cut, not wrapped: an agent is two rows whatever its
// name, which the scrolling arithmetic relies on.
func TestListAgentsStayTwoRowsWithVeryLongTitles(t *testing.T) {
	long := strings.Repeat("w", 200)
	l := newTestList(long+"1", long+"2", long+"3", long+"4")
	for _, width := range []int{20, 40, 100} {
		l.SetSize(width, 30)
		out := l.String()
		require.Equal(t, 30, strings.Count(out, "\n")+1, "width %d", width)
		// Four agents, two rows each, after the four header rows.
		lines := strings.Split(out, "\n")
		require.Contains(t, lines[listHeaderRows+rowsPerItem*3], "4.", "the fourth agent starts 6 rows in, width %d", width)
	}
}

// An empty list is never "overflowing", whatever its height: with a height under the
// header's four rows the arithmetic went negative and reported one agent that is not
// there.
func TestEmptyListNeverOverflows(t *testing.T) {
	for h := 0; h <= 8; h++ {
		l := newTestList()
		l.SetSize(100, h)
		n, overflow := l.capacity()
		require.False(t, overflow, "height %d", h)
		require.Equal(t, 0, n, "height %d", h)
		require.NotContains(t, l.String(), "more", "height %d", h)
	}
}

// A title is cut to the room there is, ellipsis included, and dropped when there is
// none: in a very narrow list it used to be left whole.
func TestListTitleIsCutToTheWidth(t *testing.T) {
	long := strings.Repeat("w", 90)
	// The list is 90% of its width, less 3, the number prefix (4) and 1.
	for _, tc := range []struct{ width, ws int }{
		{8, 0},   // no room at all
		{12, 2},  // two cells: no room for an ellipsis
		{20, 7},  // 10 cells: 7 and "..."
		{40, 25}, // 28 cells: 25 and "..."
	} {
		l := newTestList(long)
		l.SetSize(tc.width, 30)
		out := l.String()
		require.Equal(t, tc.ws, strings.Count(out, "w"), "width %d", tc.width)
		if tc.ws >= 3 {
			require.Contains(t, out, strings.Repeat("w", tc.ws)+"...", "width %d", tc.width)
		}
	}
}

func TestListWithFewRowsStillShowsTheSelection(t *testing.T) {
	l := sizedList(10, 6) // no room for the lines above the list: one agent at least
	l.SetSelectedInstance(7)
	require.True(t, shows(l.String(), 7))
}

func TestListScrollAfterKillAndMove(t *testing.T) {
	l := sizedList(25, 24)
	l.SetSelectedInstance(24)
	_ = l.String()
	l.MoveUp()
	require.True(t, shows(l.String(), l.selectedIdx))
	l.items = l.items[:20] // 5 agents are gone
	l.selectedIdx = 19
	require.True(t, shows(l.String(), 19))
	l.items = l.items[:4]
	l.selectedIdx = 3
	out := l.String()
	_, _, count := shownRange(out, 25)
	require.Equal(t, 4, count)
	require.Equal(t, 0, l.offset)
}
