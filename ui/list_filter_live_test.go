package ui

import (
	"claude-squad/session"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 40 agents, every second one "x-NN": 20 of them pass a filter of "x-".
func halfMatching() *List {
	titles := make([]string, 40)
	for i := range titles {
		if i%2 == 0 {
			titles[i] = fmt.Sprintf("x-%02d", i)
		} else {
			titles[i] = fmt.Sprintf("other-%02d", i)
		}
	}
	l := newTestList(titles...)
	l.SetSize(100, 24) // 20 rows of agents, 2 for the "more" lines: 9 agents
	return l
}

func TestFilteredListScrollsAmongTheMatches(t *testing.T) {
	l := halfMatching()
	l.SetFilter("x-")

	out := l.String()
	require.Contains(t, out, "x-00")
	require.Contains(t, out, "x-16", "nine matches fit")
	require.NotContains(t, out, "x-18")
	require.NotContains(t, out, "other-", "hidden agents take no rows")
	require.Contains(t, out, "↓ 11 more", "the count is of matches, not of all agents")
	require.NotContains(t, out, "↑")

	// Down to the last match: the list scrolls and keeps it in view.
	for i := 0; i < 19; i++ {
		l.Down()
	}
	require.Equal(t, "x-38", selectedTitle(l))
	out = l.String()
	require.Contains(t, out, "x-38")
	require.Contains(t, out, "↑ 11 more")
	require.NotContains(t, out, "↓")
	require.NotContains(t, out, "other-")
}

func TestScrollingSelectionStaysVisibleWhileMovingInAFilteredList(t *testing.T) {
	l := halfMatching()
	l.SetFilter("x-")
	for step := 0; step < 45; step++ {
		l.Down()
		require.Contains(t, l.String(), selectedTitle(l), "down, step %d", step)
	}
	for step := 0; step < 45; step++ {
		l.Up()
		require.Contains(t, l.String(), selectedTitle(l), "up, step %d", step)
	}
}

func TestNarrowingAScrolledListResetsTheScroll(t *testing.T) {
	l := halfMatching()
	l.SetSelectedInstance(38)
	_ = l.String()
	require.Greater(t, l.offset, 0)

	l.SetFilter("x-0") // x-00, x-02, x-04, x-06, x-08
	out := l.String()
	require.Equal(t, 0, l.offset)
	require.NotContains(t, out, "more", "everything that matches fits")
	require.Equal(t, "x-00", selectedTitle(l))

	l.ClearFilter()
	require.Contains(t, l.String(), "x-00", "after clearing, the selected agent is in view")
}

func TestFilteredListKeepsSubtitlesAndTheWaitingMarker(t *testing.T) {
	l := newTestList("iStorey PM", "other", "iStorey Codex")
	l.SetSize(100, 30)
	l.SetBranchPrefix("istall/")
	l.items[0].Branch = "istall/istorey-pm"
	l.items[0].SetStatus(session.Waiting)
	l.items[1].SetStatus(session.Waiting) // hidden: its marker is not drawn
	l.items[2].SetStatus(session.Running)
	l.SetFilter("istorey")
	out := l.String()
	require.Contains(t, out, "istorey-pm", "the subtitle")
	require.NotContains(t, out, "istall/istorey-pm", "with the branch prefix cut")
	require.Equal(t, 1, strings.Count(out, strings.TrimSpace(waitingIcon)), "the waiting marker of the visible agent only")
}

// The live-reload paths keep the selection on an agent that is drawn.
func TestRemovingTheSelectedAgentUnderAFilterSelectsAVisibleOne(t *testing.T) {
	l := newTestList("a1", "b1", "a2", "b2", "a3")
	l.SetSize(100, 40)
	l.SetFilter("a")
	require.Equal(t, "a1", selectedTitle(l))

	require.True(t, l.RemoveInstance(l.items[0])) // a1, which was selected
	require.Equal(t, "a2", selectedTitle(l), "the next match, not the hidden b1 that moved into its place")

	l.SetSelectedInstance(3) // a3, now the last row
	require.True(t, l.RemoveInstance(l.items[3]))
	require.Equal(t, "a2", selectedTitle(l), "the previous match at the end")

	require.True(t, l.RemoveInstance(l.items[1])) // a2: the last match
	require.Nil(t, l.GetSelectedInstance())
	require.Contains(t, l.String(), `No agents match "a"`)
}

func TestReplacingTheSelectedAgentWithOneTheFilterHides(t *testing.T) {
	l := newTestList("a1", "a2")
	l.SetSize(100, 40)
	l.SetFilter("a")
	repl, err := session.NewInstance(session.InstanceOptions{Title: "zzz", Path: ".", Program: "echo"})
	require.NoError(t, err)
	require.True(t, l.ReplaceInstance(l.items[0], repl))
	require.Equal(t, "a2", selectedTitle(l), "the selection is a drawn agent")
}
