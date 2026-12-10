package ui

import (
	"claude-squad/session"
	"fmt"
	"regexp"
	"strings"

	"github.com/charmbracelet/bubbles/viewport"
	"github.com/charmbracelet/lipgloss"
)

var previewPaneStyle = lipgloss.NewStyle().
	Foreground(lipgloss.AdaptiveColor{Light: "#1a1a1a", Dark: "#dddddd"})

// scrollIndicatorStyle is the fixed line shown at the bottom of the pane while it is
// in scroll mode. It is drawn outside the scrolled content, so it cannot scroll away.
var scrollIndicatorStyle = lipgloss.NewStyle().
	Bold(true).
	Foreground(lipgloss.AdaptiveColor{Light: "#1a1a1a", Dark: "#1a1a1a"}).
	Background(lipgloss.AdaptiveColor{Light: "#FFD700", Dark: "#FFD700"})

const scrollIndicatorText = "SCROLL MODE: frozen, not live. Esc or scroll to the bottom for the live view"

type PreviewPane struct {
	width  int
	height int

	previewState previewState
	isScrolling  bool
	// scrollInstance is the instance the scroll snapshot belongs to. The pane is shared
	// by every instance, so scroll mode ends when another one is shown.
	scrollInstance *session.Instance
	viewport       viewport.Model
}

type previewState struct {
	// fallback is true if the preview pane is displaying fallback text
	fallback bool
	// text is the text displayed in the preview pane
	text string
}

func NewPreviewPane() *PreviewPane {
	return &PreviewPane{
		viewport: viewport.New(0, 0),
	}
}

func (p *PreviewPane) SetSize(width, maxHeight int) {
	p.width = width
	p.height = maxHeight
	p.viewport.Width = width
	// One row is the scroll indicator.
	p.viewport.Height = maxHeight - 1
	if p.viewport.Height < 0 {
		p.viewport.Height = 0
	}
}

// setFallbackState sets the preview state with fallback text and a message
func (p *PreviewPane) setFallbackState(message string) {
	// The snapshot of a scrolled instance is of no use under a fallback message.
	p.leaveScrollMode()
	p.previewState = previewState{
		fallback: true,
		text:     lipgloss.JoinVertical(lipgloss.Center, FallBackText, "", message),
	}
}

// leaveScrollMode ends scroll mode without reading the instance: the next
// UpdateContent shows it live.
func (p *PreviewPane) leaveScrollMode() {
	p.isScrolling = false
	p.scrollInstance = nil
	p.viewport.SetContent("")
	p.viewport.GotoTop()
}

// enterScrollMode captures the instance's whole history into the viewport, at the
// bottom, and freezes the pane on it.
func (p *PreviewPane) enterScrollMode(instance *session.Instance) error {
	content, err := instance.PreviewFullHistory()
	if err != nil {
		return err
	}
	p.viewport.SetContent(strings.TrimRight(content, "\n"))
	// With no history above the screen there is nothing to scroll to: stay live
	// instead of freezing the pane on what it already shows.
	if p.viewport.TotalLineCount() <= p.viewport.Height {
		p.leaveScrollMode()
		return nil
	}
	p.viewport.GotoBottom()
	// The wheel notch that entered scroll mode also scrolls: one line up.
	p.viewport.LineUp(1)
	p.isScrolling = true
	p.scrollInstance = instance
	return nil
}

// Updates the preview pane content with the tmux pane content
func (p *PreviewPane) UpdateContent(instance *session.Instance) error {
	// Scroll mode belongs to the instance it was entered on. A pane that went on
	// showing another instance's frozen history would look stuck on every session.
	if p.isScrolling && instance != p.scrollInstance {
		p.leaveScrollMode()
	}

	switch {
	case instance == nil:
		p.setFallbackState("No agents running yet. Spin up a new instance with 'n' to get started!")
		return nil
	case instance.Status == session.Loading:
		p.setFallbackState("Setting up workspace...")
		return nil
	case instance.Status == session.Paused:
		p.setFallbackState(lipgloss.JoinVertical(lipgloss.Center,
			"Session is paused. Press 'r' to resume.",
			"",
			lipgloss.NewStyle().
				Foreground(lipgloss.AdaptiveColor{
					Light: "#FFD700",
					Dark:  "#FFD700",
				}).
				Render(fmt.Sprintf(
					"The instance can be checked out at '%s' (copied to your clipboard)",
					instance.Branch,
				)),
		))
		return nil
	}

	// A scrolled pane keeps its snapshot until the user leaves scroll mode.
	if p.isScrolling {
		return nil
	}

	content, err := instance.Preview()
	if err != nil {
		return err
	}

	// Always update the preview state with content, even if empty
	// This ensures that newly created instances will display their content immediately
	if len(content) == 0 && !instance.Started() {
		p.setFallbackState("Please enter a name for the instance.")
	} else {
		// Update the preview state with the current content
		p.previewState = previewState{
			fallback: false,
			text:     content,
		}
	}
	return nil
}

var ansiSeq = regexp.MustCompile(`\x1b\[[0-9:;<=>?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// renderLive fits a tmux pane capture into width x height cells. It keeps the bottom
// rows, where the prompt and the newest output are, cuts lines that are wider than the
// pane instead of letting them wrap into extra rows, ignores the blank rows a capture
// ends with, and pads short content with blank rows so the result is exactly height
// rows.
func renderLive(text string, width, height int) string {
	if height <= 0 {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	// A capture ends with a newline and with the blank rows under the cursor.
	for len(lines) > 0 && strings.TrimSpace(ansiSeq.ReplaceAllString(lines[len(lines)-1], "")) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > height {
		lines = lines[len(lines)-height:]
	}
	if width > 0 {
		cut := lipgloss.NewStyle().MaxWidth(width)
		for i, l := range lines {
			if lipgloss.Width(l) > width {
				lines[i] = cut.Render(l)
			}
		}
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// Returns the preview pane content as a string.
func (p *PreviewPane) String() string {
	if p.width == 0 || p.height == 0 {
		return strings.Repeat("\n", p.height)
	}

	if p.previewState.fallback {
		// Calculate available height for fallback text
		availableHeight := p.height - 3 - 4 // 2 for borders, 1 for margin, 1 for padding

		// Count the number of lines in the fallback text
		fallbackLines := len(strings.Split(p.previewState.text, "\n"))

		// Calculate padding needed above and below to center the content
		totalPadding := availableHeight - fallbackLines
		topPadding := 0
		bottomPadding := 0
		if totalPadding > 0 {
			topPadding = totalPadding / 2
			bottomPadding = totalPadding - topPadding // accounts for odd numbers
		}

		// Build the centered content
		var lines []string
		if topPadding > 0 {
			lines = append(lines, strings.Repeat("\n", topPadding))
		}
		lines = append(lines, p.previewState.text)
		if bottomPadding > 0 {
			lines = append(lines, strings.Repeat("\n", bottomPadding))
		}

		// Center both vertically and horizontally
		return previewPaneStyle.
			Width(p.width).
			Align(lipgloss.Center).
			Render(strings.Join(lines, ""))
	}

	// In scroll mode the viewport shows the frozen history, with a fixed line under it
	// that says so.
	if p.isScrolling {
		// Cut the text to the width first: Width() wraps, and a second row would push
		// the pane one row taller than it is.
		text := scrollIndicatorText
		if len(text) > p.width {
			text = text[:p.width]
		}
		indicator := scrollIndicatorStyle.Width(p.width).Render(text)
		return lipgloss.JoinVertical(lipgloss.Left, p.viewport.View(), indicator)
	}

	return previewPaneStyle.Width(p.width).Render(renderLive(p.previewState.text, p.width, p.height))
}

// IsScrolling reports whether the pane is in scroll mode.
func (p *PreviewPane) IsScrolling() bool { return p.isScrolling }

// ScrollUp scrolls up in the viewport. From the live view it enters scroll mode first.
func (p *PreviewPane) ScrollUp(instance *session.Instance) error {
	if instance == nil || instance.Status == session.Paused {
		return nil
	}

	if !p.isScrolling {
		return p.enterScrollMode(instance)
	}

	// Already in scroll mode, just scroll the viewport
	p.viewport.LineUp(1)
	return nil
}

// ScrollDown scrolls down in the viewport. It does nothing from the live view, which
// is already at the bottom: a wheel turned that way must not freeze the pane. Reaching
// the bottom of the history ends scroll mode and the pane is live again.
func (p *PreviewPane) ScrollDown(instance *session.Instance) error {
	if instance == nil || instance.Status == session.Paused || !p.isScrolling {
		return nil
	}

	p.viewport.LineDown(1)
	if p.viewport.AtBottom() {
		return p.ResetToNormalMode(instance)
	}
	return nil
}

// ResetToNormalMode exits scroll mode and returns to normal mode
func (p *PreviewPane) ResetToNormalMode(instance *session.Instance) error {
	if !p.isScrolling {
		return nil
	}
	p.leaveScrollMode()
	if instance == nil || instance.Status == session.Paused {
		return nil
	}

	// Immediately update content instead of waiting for next UpdateContent call
	content, err := instance.Preview()
	if err != nil {
		return err
	}
	p.previewState = previewState{fallback: false, text: content}
	return nil
}
