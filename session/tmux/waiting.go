package tmux

import (
	"regexp"
	"strings"
)

// waitingTailLines is how much of the bottom of the pane is searched for a prompt. A
// prompt that is waiting for an answer is the last thing drawn; the same words higher
// up are an answered prompt or something the agent printed.
const waitingTailLines = 14

// waitingPrompts are texts that agents show while they wait for a person to answer a
// question or to approve something. They do not depend on the program that was started,
// so an agent run through a wrapper script is recognised as well.
var waitingPrompts = []string{
	// Claude Code: permission and plan prompts, and questions.
	"No, and tell Claude what to do differently",
	"Do you want to proceed?",
	"Do you want to make this edit",
	"Do you want to create",
	"Would you like to proceed?",
	"Enter to select · ↑/↓ to navigate",
	// Codex: approvals.
	"Would you like to run the following command?",
	"Yes, proceed (y)",
	"Press enter to confirm or esc to cancel",
	"Allow command?",
	// Gemini CLI: tool confirmations.
	"Yes, allow once",
	"Waiting for user confirmation",
	// Aider.
	"(Y)es/(N)o/(D)on't ask again",
}

// questionFooter is the footer Claude Code draws under a question since 2.1.358. Its
// settings pages have the same one, so it counts only under a question's title row.
var questionFooter = regexp.MustCompile(`↑/↓ to navigate · (←/→ to switch · )?(enter to select|space to toggle)\b`)

// questionTitle is the first row of a question: "Ask · Layout", or "Ask  Tests  Branch
// Submit" when there are several.
var questionTitle = regexp.MustCompile(`^Ask\b`)

// paneRule is a line across the pane, such as the one above a question or a settings page.
var paneRule = regexp.MustCompile(`^[─━▀▄▔]{3}`)

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9:;<=>?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// HasWaitingPrompt reports whether a pane snapshot shows an agent waiting for a person
// to answer, whatever program is running in the pane.
func HasWaitingPrompt(content string) bool {
	lines := strings.Split(ansiEscape.ReplaceAllString(content, ""), "\n")
	// Drop the empty lines at the bottom of the pane, then look at what is left.
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if showsQuestion(lines[:end]) {
		return true
	}
	start := end - waitingTailLines
	if start < 0 {
		start = 0
	}
	tail := strings.Join(lines[start:end], "\n")
	for _, p := range waitingPrompts {
		if strings.Contains(tail, p) {
			return true
		}
	}
	return false
}

// showsQuestion reports whether the last thing on the screen is one of Claude Code's
// questions: its footer in the last two rows (a narrow pane wraps it), and its title
// directly under the nearest rule above.
func showsQuestion(lines []string) bool {
	var rows []string
	for _, l := range lines {
		if l = strings.ReplaceAll(l, "\u00a0", " "); strings.TrimSpace(l) != "" {
			rows = append(rows, l)
		}
	}
	if len(rows) < 2 {
		return false
	}
	footer := strings.Join(strings.Fields(strings.Join(rows[len(rows)-2:], " ")), " ")
	if !questionFooter.MatchString(footer) {
		return false
	}
	for i := len(rows) - 2; i >= 0; i-- {
		if paneRule.MatchString(rows[i]) {
			return questionTitle.MatchString(strings.TrimSpace(rows[i+1]))
		}
	}
	return false
}
