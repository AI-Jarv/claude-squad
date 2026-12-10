package app

import (
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

// handleSearchState runs the list's search box, opened with "/". Each character narrows the
// list at once. Enter closes the box and keeps the filter (empty, it shows everything);
// Esc closes it and clears the filter.
func (m *home) handleSearchState(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	filter := m.list.Filter()
	switch msg.Type {
	case tea.KeyEsc, tea.KeyCtrlC:
		m.list.ClearFilter()
		m.state = stateDefault
	case tea.KeyEnter:
		m.list.CloseSearch()
		m.state = stateDefault
	case tea.KeyBackspace:
		if filter != "" {
			_, size := utf8.DecodeLastRuneInString(filter)
			m.list.SetFilter(filter[:len(filter)-size])
		}
	case tea.KeyUp:
		m.list.Up()
	case tea.KeyDown:
		m.list.Down()
	case tea.KeySpace:
		m.list.SetFilter(filter + " ")
	case tea.KeyRunes:
		m.list.SetFilter(filter + string(msg.Runes))
	default:
		return m, nil
	}
	return m, m.instanceChanged()
}
