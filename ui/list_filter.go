package ui

import (
	"claude-squad/session"
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
)

// The list can be narrowed to the agents whose title or branch contains a text. While a
// filter is on, the selection is always an agent that is drawn: an action that works on
// "the selected agent" can never reach a hidden one. selectedIdx stays an index into
// items, and GetSelectedInstance returns nil when the filter leaves nothing to select.

var filterStyle = lipgloss.NewStyle().
	Foreground(lipgloss.AdaptiveColor{Light: "#d98a00", Dark: "#f5a623"})

// matches reports whether an agent passes the filter: its title or branch contains the
// text, whatever the case. Everything passes when there is no filter.
func (l *List) matches(inst *session.Instance) bool {
	if l.filter == "" {
		return true
	}
	f := strings.ToLower(l.filter)
	return strings.Contains(strings.ToLower(inst.Title), f) ||
		strings.Contains(strings.ToLower(inst.Branch), f)
}

// visible returns the indexes in items of the agents that are drawn, in order.
func (l *List) visible() []int {
	idx := make([]int, 0, len(l.items))
	for i, item := range l.items {
		if l.matches(item) {
			idx = append(idx, i)
		}
	}
	return idx
}

// Filter returns the text the list is narrowed to ("" when it shows everything).
func (l *List) Filter() string { return l.filter }

// Searching reports whether the search box is open.
func (l *List) Searching() bool { return l.searching }

// OpenSearch opens the search box, keeping the filter that is on so it can be edited.
func (l *List) OpenSearch() { l.searching = true }

// CloseSearch closes the search box and keeps the filter.
func (l *List) CloseSearch() { l.searching = false }

// SetFilter narrows the list to the agents matching text. If the selected agent no
// longer matches, the first match is selected.
func (l *List) SetFilter(text string) {
	l.filter = text
	l.selectFirstMatchIfHidden()
	l.ensureVisible()
}

// ClearFilter shows every agent again and closes the search box. The selected agent
// stays selected.
func (l *List) ClearFilter() {
	l.filter = ""
	l.searching = false
	l.ensureVisible()
}

// VisibleCount is how many agents are drawn.
func (l *List) VisibleCount() int { return len(l.visible()) }

func (l *List) selectFirstMatchIfHidden() {
	if l.GetSelectedInstance() != nil {
		return
	}
	if vis := l.visible(); len(vis) > 0 {
		l.selectedIdx = vis[0]
	}
}

// fixSelection brings selectedIdx back to an agent that is drawn after one was removed:
// the next agent that matches, else the previous one.
func (l *List) fixSelection() {
	if len(l.items) == 0 {
		l.selectedIdx = 0
		return
	}
	if l.selectedIdx >= len(l.items) {
		l.selectedIdx = len(l.items) - 1
	}
	if l.selectedIdx < 0 {
		l.selectedIdx = 0
	}
	if l.matches(l.items[l.selectedIdx]) {
		return
	}
	for i := l.selectedIdx + 1; i < len(l.items); i++ {
		if l.matches(l.items[i]) {
			l.selectedIdx = i
			return
		}
	}
	for i := l.selectedIdx - 1; i >= 0; i-- {
		if l.matches(l.items[i]) {
			l.selectedIdx = i
			return
		}
	}
}

// step returns the index of the next agent that is drawn in direction dir (+1 or -1),
// wrapping around the ends. It returns selectedIdx when there is none.
func (l *List) step(dir int) int {
	n := len(l.items)
	for k := 1; k <= n; k++ {
		j := ((l.selectedIdx+dir*k)%n + n) % n
		if l.matches(l.items[j]) {
			return j
		}
	}
	return l.selectedIdx
}

// neighbour returns the index of the nearest agent that is drawn on the given side of
// the selection, without wrapping, or -1 when there is none.
func (l *List) neighbour(dir int) int {
	for j := l.selectedIdx + dir; j >= 0 && j < len(l.items); j += dir {
		if l.matches(l.items[j]) {
			return j
		}
	}
	return -1
}

// statusLine is the row under the list's title: the search box while it is open, else
// the filter that is on, so a narrowed list is never mistaken for the whole one.
func (l *List) statusLine(width int) string {
	var s string
	switch {
	case l.searching:
		s = "/" + l.filter + "█"
		if l.filter != "" {
			s += fmt.Sprintf("  (%d of %d)", l.VisibleCount(), len(l.items))
		}
	case l.filter != "":
		s = fmt.Sprintf("filter: %s (%d of %d)", l.filter, l.VisibleCount(), len(l.items))
	default:
		return ""
	}
	if width > 1 && runewidth.StringWidth(s) > width {
		s = runewidth.Truncate(s, width, "…")
	}
	return filterStyle.Render(s)
}
