package overlay

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// ProjectPicker asks which project a new agent belongs to: a short list of names, chosen with the
// arrow keys (or j/k, or the number shown) and Enter. Escape cancels.
type ProjectPicker struct {
	names  []string
	cursor int
	width  int
}

// NewProjectPicker creates a picker over the given project names, with the first selected.
func NewProjectPicker(names []string) *ProjectPicker {
	return &ProjectPicker{names: names}
}

// SetWidth sets the rendering width.
func (p *ProjectPicker) SetWidth(w int) { p.width = w }

// Selected returns the index of the highlighted project.
func (p *ProjectPicker) Selected() int { return p.cursor }

// HandleKeyPress moves the selection. It reports chosen when Enter (or a listed number) picks a
// project, and cancelled when Escape or ctrl+c closes the picker.
func (p *ProjectPicker) HandleKeyPress(msg tea.KeyMsg) (chosen bool, cancelled bool) {
	switch msg.String() {
	case "esc", "ctrl+c":
		return false, true
	case "enter":
		return len(p.names) > 0, false
	case "up", "k":
		if p.cursor > 0 {
			p.cursor--
		}
	case "down", "j":
		if p.cursor < len(p.names)-1 {
			p.cursor++
		}
	default:
		if s := msg.String(); len(s) == 1 && s[0] >= '1' && s[0] <= '9' {
			if i := int(s[0] - '1'); i < len(p.names) {
				p.cursor = i
				return true, false
			}
		}
	}
	return false, false
}

var (
	projPickStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("62")).
			Padding(1, 2)
	projPickTitleStyle    = lipgloss.NewStyle().Bold(true)
	projPickSelectedStyle = lipgloss.NewStyle().Background(lipgloss.Color("62")).Foreground(lipgloss.Color("0"))
	projPickDimStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
)

// Render draws the picker.
func (p *ProjectPicker) Render() string {
	var s strings.Builder
	s.WriteString(projPickTitleStyle.Render("Which project?"))
	s.WriteString("\n\n")
	for i, name := range p.names {
		line := fmt.Sprintf("%d) %s", i+1, name)
		if i == p.cursor {
			s.WriteString(projPickSelectedStyle.Render("> " + line))
		} else {
			s.WriteString("  " + line)
		}
		s.WriteString("\n")
	}
	s.WriteString("\n")
	s.WriteString(projPickDimStyle.Render("↑/↓ or number, enter to choose, esc to cancel"))
	style := projPickStyle
	if p.width > 0 {
		style = style.Width(p.width)
	}
	return style.Render(s.String())
}
