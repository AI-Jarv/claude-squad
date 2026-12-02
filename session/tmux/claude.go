package tmux

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// What this file knows about Claude Code's screen. Its idle screen is the input box,
// the line that starts with ❯ between two horizontal rules, with the footer (mode
// line) below:
//
//	────────────────────────────────────────────────────────────
//	❯
//	────────────────────────────────────────────────────────────
//	  ⏵⏵ accept edits on (shift+tab to cycle)
//
// A dialog also draws a ❯ (the selector), so ❯ alone proves nothing: readiness is the
// box itself, and a screen that looks like a dialog is never ready. A real dialog
// replaces the input box, so the dialog tests look at the box and what is below it,
// never at the conversation above it, which may quote any of these texts.

var ansiRegex = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// stripANSI removes terminal escape sequences, as capture-pane -e leaves them in.
func stripANSI(s string) string { return ansiRegex.ReplaceAllString(s, "") }

// numberedOption matches a dialog's selected, numbered option: "❯ 1. Yes". (\s does not
// match a non-breaking space, which Claude may draw after the glyph.)
var numberedOption = regexp.MustCompile(`^[\s\x{00A0}]*❯[\s\x{00A0}]*\d+[.)]`)

// claudeDialogs are texts of Claude Code's folder-trust, MCP-approval, permission and
// first-run screens, in lower case. A screen showing one is not ready for a prompt.
// This is a second guard: the first is that the input box must be there (claudeReady).
// None of these screens is ever answered from here.
var claudeDialogs = []string{
	"enter to confirm",
	"esc to cancel",
	"do you trust the files in this folder?",
	"do you trust the contents of this directory?",
	"quick safety check",
	"yes, i trust this folder",
	"new mcp server",
	"do you want to proceed?",
	"choose the text style",
	"select login method",
	"do you want to use this api key?",
	"bypass permissions mode",
	"press enter to continue",
}

// isRule reports whether a line is a horizontal rule: ─ from end to end, or with a
// short label in it, as Claude Code draws a named session (`────── my-session ──`).
// It must start and end with ─ and be mostly ─.
func isRule(line string) bool {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "─") || !strings.HasSuffix(line, "─") {
		return false
	}
	dashes := strings.Count(line, "─")
	other := utf8.RuneCountInString(line) - dashes
	return dashes >= 10 && other <= 40 && dashes >= 2*other
}

// claudeBox is the input box found on a screen: the line numbers (of the lines split
// at "\n") of its upper rule and lower rule.
type claudeBox struct {
	lines        []string
	upper, lower int
}

// findClaudeBox finds the last input box on a screen (ANSI already stripped): a ❯ line
// with a rule directly above it and another rule somewhere below it. Nothing else is
// required of it; claudeReady also wants a footer.
func findClaudeBox(screen string) (claudeBox, bool) {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 2; i >= 0; i-- {
		if !isRule(lines[i]) || !strings.HasPrefix(strings.TrimSpace(lines[i+1]), "❯") {
			continue
		}
		for j := i + 2; j < len(lines); j++ {
			if isRule(lines[j]) {
				return claudeBox{lines: lines, upper: i, lower: j}, true
			}
		}
	}
	return claudeBox{}, false
}

// text is what is between the rules.
func (b claudeBox) text() string { return strings.Join(b.lines[b.upper+1:b.lower], "\n") }

// footer is the lines under the lower rule.
func (b claudeBox) footer() []string { return b.lines[b.lower+1:] }

func (b claudeBox) hasFooter() bool {
	for _, l := range b.footer() {
		if strings.TrimSpace(l) != "" {
			return true
		}
	}
	return false
}

// showsDialog reports whether the box, or anything under its upper rule, looks like a
// dialog. What is above the box is the conversation and is not looked at.
func (b claudeBox) showsDialog() bool {
	below := strings.Join(b.lines[b.upper:], "\n")
	lower := strings.ToLower(below)
	for _, d := range claudeDialogs {
		if strings.Contains(lower, d) {
			return true
		}
	}
	for _, line := range b.lines[b.upper:] {
		if numberedOption.MatchString(line) {
			return true
		}
	}
	return false
}

// claudeReady reports whether a pane snapshot shows Claude's idle input box, with a
// footer, and no dialog in or under it.
func claudeReady(content string) bool {
	box, ok := findClaudeBox(stripANSI(content))
	return ok && box.hasFooter() && !box.showsDialog()
}

// claudeBusy reports whether Claude says it is working: "esc to interrupt" in the
// footer, under the box. The same words in the box or the conversation mean nothing.
func claudeBusy(screen string) bool {
	box, ok := findClaudeBox(screen)
	if !ok {
		return false
	}
	return strings.Contains(strings.ToLower(strings.Join(box.footer(), "\n")), "esc to interrupt")
}

// pasteMarker is how Claude shows a long paste in the input box instead of its text.
const pasteMarker = "[pasted text"

// promptSnippet is the start of the prompt's first line, which is what to look for in
// the input box to tell whether the pasted text is still there.
func promptSnippet(prompt string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	first = strings.TrimSpace(first)
	if utf8.RuneCountInString(first) > 24 {
		first = string([]rune(first)[:24])
	}
	return first
}

// claudeBoxHolds reports whether the input box on screen holds the pasted prompt: its
// text or Claude's placeholder for it. boxFound is false if there is no box (a footer
// is not needed to find one).
func claudeBoxHolds(screen, snippet string) (holds, boxFound bool) {
	box, ok := findClaudeBox(screen)
	if !ok {
		return false, false
	}
	text := box.text()
	return (snippet != "" && strings.Contains(text, snippet)) || strings.Contains(strings.ToLower(text), pasteMarker), true
}
