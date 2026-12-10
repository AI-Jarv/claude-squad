package ui

import (
	"claude-squad/log"
	"claude-squad/session"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// filterList is a list whose agents have the given titles, drawn in a pane of 100x60.
func filterList(titles ...string) *List {
	l := newTestList(titles...)
	l.SetSize(100, 60)
	return l
}

// quietLogs sets up the logger that Kill writes to.
func quietLogs(t *testing.T) {
	t.Helper()
	log.Initialize(false)
	t.Cleanup(log.Close)
}

func titlesShown(l *List) []string {
	var out []string
	for _, i := range l.visible() {
		out = append(out, l.items[i].Title)
	}
	return out
}

func selectedTitle(l *List) string {
	if s := l.GetSelectedInstance(); s != nil {
		return s.Title
	}
	return "<none>"
}

func TestFilterNarrowsTheListCaseInsensitively(t *testing.T) {
	l := filterList("iStorey PM", "parking PM", "iStorey Codex", "Other", "ISTOREY lane")
	l.SetFilter("istorey")
	require.Equal(t, []string{"iStorey PM", "iStorey Codex", "ISTOREY lane"}, titlesShown(l))
	l.SetFilter("ISTOREY C")
	require.Equal(t, []string{"iStorey Codex"}, titlesShown(l))
	l.SetFilter("")
	require.Len(t, titlesShown(l), 5)
}

func TestFilterMatchesTheBranchToo(t *testing.T) {
	l := filterList("alpha", "beta", "gamma")
	l.items[1].Branch = "istall/IStorey-fix"
	l.SetFilter("istorey")
	require.Equal(t, []string{"beta"}, titlesShown(l))
}

func TestFilteredListDrawsOnlyTheMatches(t *testing.T) {
	l := filterList("iStorey PM", "parking PM", "iStorey Codex")
	l.SetFilter("istorey")
	out := l.String()
	require.Contains(t, out, "iStorey PM")
	require.Contains(t, out, "iStorey Codex")
	require.NotContains(t, out, "parking PM")
	// Numbers are the agents' places in the whole list, so "3." is still the third.
	require.Contains(t, out, "3. ")
	require.NotContains(t, out, "2. ")
}

func TestFilterIsShownWithTheCount(t *testing.T) {
	titles := make([]string, 19)
	for i := range titles {
		titles[i] = fmt.Sprintf("lane %02d", i)
	}
	for _, i := range []int{3, 7, 11, 15} {
		titles[i] = fmt.Sprintf("iStorey %02d", i)
	}
	l := filterList(titles...)

	require.NotContains(t, l.String(), "filter:", "nothing shown while there is no filter")

	l.SetFilter("istorey")
	require.Contains(t, l.String(), "filter: istorey (4 of 19)")

	l.OpenSearch()
	out := l.String()
	require.Contains(t, out, "/istorey")
	require.Contains(t, out, "(4 of 19)")

	l.CloseSearch()
	require.Contains(t, l.String(), "filter: istorey (4 of 19)", "closing the box keeps the filter shown")

	l.ClearFilter()
	require.NotContains(t, l.String(), "filter:")
}

func TestSelectionMovesToTheFirstMatchWhenFilteredOut(t *testing.T) {
	l := filterList("a1", "b1", "a2", "b2")
	l.SetSelectedInstance(3) // b2
	l.SetFilter("a")
	require.Equal(t, "a1", selectedTitle(l))

	// A selection that still matches stays where it is.
	l.ClearFilter()
	l.SetSelectedInstance(2) // a2
	l.SetFilter("a")
	require.Equal(t, "a2", selectedTitle(l))
	l.SetFilter("a2")
	require.Equal(t, "a2", selectedTitle(l))
}

func TestNavigationOnlyVisitsTheMatches(t *testing.T) {
	l := filterList("a1", "b1", "a2", "b2", "a3")
	l.SetFilter("a")
	var seen []string
	for i := 0; i < 4; i++ {
		seen = append(seen, selectedTitle(l))
		l.Down()
	}
	require.Equal(t, []string{"a1", "a2", "a3", "a1"}, seen, "down wraps among the matches")
	require.Equal(t, "a2", selectedTitle(l))
	l.Up()
	l.Up()
	require.Equal(t, "a3", selectedTitle(l), "up wraps too")
}

func TestClearingTheFilterKeepsTheSelectedAgent(t *testing.T) {
	l := filterList("a1", "b1", "a2")
	l.SetFilter("a")
	l.Down()
	require.Equal(t, "a2", selectedTitle(l))
	l.ClearFilter()
	require.Equal(t, "a2", selectedTitle(l))
	require.Len(t, titlesShown(l), 3)
	require.False(t, l.Searching())
}

func TestNoMatchesSelectsNothingAndSaysSo(t *testing.T) {
	quietLogs(t)
	l := filterList("a1", "b1")
	l.SetFilter("zzz")
	require.Nil(t, l.GetSelectedInstance())
	require.Equal(t, 0, l.VisibleCount())
	out := l.String()
	require.Contains(t, out, `No agents match "zzz"`)
	require.Contains(t, out, "(0 of 2)")

	// Nothing here may panic, or reach a hidden agent.
	l.Up()
	l.Down()
	l.Kill()
	require.False(t, l.MoveUp())
	require.False(t, l.MoveDown())
	_, err := l.Attach()
	require.Error(t, err)
	require.Len(t, l.items, 2, "nothing was killed")

	// Widening the filter selects a match again.
	l.SetFilter("b")
	require.Equal(t, "b1", selectedTitle(l))
}

func TestFilterOnAnEmptyList(t *testing.T) {
	quietLogs(t)
	l := filterList()
	l.SetFilter("x")
	require.Nil(t, l.GetSelectedInstance())
	require.NotPanics(t, func() { _ = l.String(); l.Up(); l.Down(); l.Kill() })
}

// Kill, the actions' entry point, removes the agent that is drawn as selected.
func TestKillRemovesTheVisibleSelectionNotAHiddenOne(t *testing.T) {
	quietLogs(t)
	l := filterList("a1", "b1", "a2", "b2")
	l.SetFilter("b")
	require.Equal(t, "b1", selectedTitle(l))
	l.Kill()
	require.Equal(t, []string{"a1", "a2", "b2"}, allTitles(l))
	require.Equal(t, "b2", selectedTitle(l), "the selection moves to the next match, not to a hidden agent")

	l.Kill()
	require.Equal(t, []string{"a1", "a2"}, allTitles(l))
	require.Nil(t, l.GetSelectedInstance(), "no match is left")
	l.Kill() // nothing selected: nothing is killed
	require.Equal(t, []string{"a1", "a2"}, allTitles(l))
}

func TestKillOfTheLastMatchSelectsThePreviousMatch(t *testing.T) {
	quietLogs(t)
	l := filterList("a1", "b1", "a2", "b2", "a3")
	l.SetFilter("a")
	l.SetSelectedInstance(4) // a3, the last of the list
	l.Kill()
	require.Equal(t, "a2", selectedTitle(l))
	l.SetSelectedInstance(2)
	l.Kill() // a2 has a hidden agent after it, then nothing matching
	require.Equal(t, "a1", selectedTitle(l))
}

func TestKillInstanceByPointerWorksWhateverIsSelected(t *testing.T) {
	quietLogs(t)
	l := filterList("a1", "b1", "a2")
	hidden := l.items[1]
	l.SetFilter("a")
	require.Equal(t, "a1", selectedTitle(l))
	l.KillInstance(hidden)
	require.Equal(t, []string{"a1", "a2"}, allTitles(l))
	require.Equal(t, "a1", selectedTitle(l), "the selection stays where it was")
}

func TestReorderingSwapsWithTheNeighbourThatIsSeen(t *testing.T) {
	l := filterList("a1", "b1", "a2", "b2", "a3")
	l.SetFilter("a")
	l.Down() // a2
	require.True(t, l.MoveUp())
	require.Equal(t, []string{"a2", "b1", "a1", "b2", "a3"}, allTitles(l))
	require.Equal(t, "a2", selectedTitle(l))
	require.False(t, l.MoveUp(), "nothing seen above it")
	require.True(t, l.MoveDown())
	require.Equal(t, []string{"a1", "b1", "a2", "b2", "a3"}, allTitles(l))
	require.Equal(t, "a2", selectedTitle(l))
}

func TestSelectingAHiddenAgentClearsTheFilter(t *testing.T) {
	l := filterList("a1", "b1")
	l.SetFilter("a")
	l.SetSelectedInstance(1)
	require.Equal(t, "", l.Filter())
	require.Equal(t, "b1", selectedTitle(l))
}

// A filtered list keeps what an agent's rows show: its subtitle and its status marker.
func TestFilteredListKeepsSubtitlesAndStatusMarkers(t *testing.T) {
	l := filterList("iStorey PM", "other", "iStorey Codex")
	l.items[0].Branch = "istall/istorey-pm"
	l.items[0].SetStatus(session.Ready)
	l.items[1].SetStatus(session.Ready)
	l.items[2].SetStatus(session.Running) // drawn with the spinner, not the ready marker
	l.SetFilter("istorey")
	out := l.String()
	require.Contains(t, out, "istall/istorey-pm", "the subtitle")
	require.Equal(t, 1, strings.Count(out, strings.TrimSpace(readyIcon)), "one marker: the hidden agent's is not drawn")
}

func allTitles(l *List) []string {
	out := make([]string, len(l.items))
	for i, it := range l.items {
		out[i] = it.Title
	}
	return out
}
