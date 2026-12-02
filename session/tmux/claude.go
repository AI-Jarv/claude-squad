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
// box itself, and a screen that looks like a dialog is never ready.

var ansiRegex = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// stripANSI removes terminal escape sequences, as capture-pane -e leaves them in.
func stripANSI(s string) string { return ansiRegex.ReplaceAllString(s, "") }

// numberedOption matches a dialog's selected, numbered option: "❯ 1. Yes".
var numberedOption = regexp.MustCompile(`^\s*❯\s*\d+[.)]`)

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

func isRule(line string) bool {
	line = strings.TrimSpace(line)
	return strings.Count(line, "─") >= 10 && strings.TrimSpace(strings.ReplaceAll(line, "─", "")) == ""
}

// showsDialog reports whether a screen (ANSI already stripped) looks like a dialog.
func showsClaudeDialog(screen string) bool {
	lower := strings.ToLower(screen)
	for _, d := range claudeDialogs {
		if strings.Contains(lower, d) {
			return true
		}
	}
	for _, line := range strings.Split(screen, "\n") {
		if numberedOption.MatchString(line) {
			return true
		}
	}
	return false
}

// claudeInputBox finds the input box on a screen (ANSI already stripped): the last
// ❯ line that has a rule directly above it and another rule below it, and a footer
// line under that. It returns the text between the rules.
func claudeInputBox(screen string) (box string, ok bool) {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 2; i >= 0; i-- {
		if !isRule(lines[i]) || !strings.HasPrefix(strings.TrimSpace(lines[i+1]), "❯") {
			continue
		}
		for j := i + 2; j < len(lines); j++ {
			if !isRule(lines[j]) {
				continue
			}
			for _, footer := range lines[j+1:] {
				if strings.TrimSpace(footer) != "" {
					return strings.Join(lines[i+1:j], "\n"), true
				}
			}
			break
		}
	}
	return "", false
}

// claudeReady reports whether a pane snapshot shows Claude's idle input box and no
// dialog.
func claudeReady(content string) bool {
	screen := stripANSI(content)
	if showsClaudeDialog(screen) {
		return false
	}
	_, ok := claudeInputBox(screen)
	return ok
}

// claudeBusy reports whether Claude says it is working ("esc to interrupt").
func claudeBusy(screen string) bool {
	return strings.Contains(strings.ToLower(screen), "esc to interrupt")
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
// text or Claude's placeholder for it.
func claudeBoxHolds(screen, snippet string) (holds, boxFound bool) {
	box, ok := claudeInputBox(screen)
	if !ok {
		return false, false
	}
	lower := strings.ToLower(box)
	return (snippet != "" && strings.Contains(box, snippet)) || strings.Contains(lower, pasteMarker), true
}
