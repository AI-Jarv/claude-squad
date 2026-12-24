package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHasWaitingPrompt(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    bool
	}{
		{"claude permission", "Bash command\n  rm x\n Do you want to proceed?\n ❯ 1. Yes\n   2. No, and tell Claude what to do differently (esc)\n", true},
		{"claude question", "Which one?\n ❯ 1. A\n   2. B\nEnter to select · ↑/↓ to navigate · Esc to cancel\n", true},
		{"codex approval", "Would you like to run the following command?\n  $ ls\n› 1. Yes, proceed (y)\n", true},
		{"gemini confirmation", "Apply this change?\n● 1. Yes, allow once\n  2. No\n", true},
		{"aider", "Run shell command? (Y)es/(N)o/(D)on't ask again [Yes]:", true},
		{"colour codes inside the phrase", "\x1b[1mDo you want to\x1b[0m proceed?", true},
		{"colour codes around one phrase", "\x1b[33mYes, allow once\x1b[0m\n", true},
		{"finished agent", "Done. I changed three files.\n\n❯ \n", false},
		{"working agent", "✻ Thinking… (12s · esc to interrupt)\n", false},
		{"empty", "", false},
		{"trailing blank lines are not part of the tail", "Do you want to proceed?\n" + strings.Repeat("\n", 40), true},
		{"an answered prompt scrolled up", "Do you want to proceed?\n" + strings.Repeat("output line\n", 30) + "❯ \n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, HasWaitingPrompt(tt.content))
		})
	}
}

// Detection does not depend on the program that was started: an agent run through a
// wrapper script is the case this exists for. And a waiting agent does not make
// hasPrompt true, which is what auto-yes answers.
func TestAutoYesPromptIsNotWidened(t *testing.T) {
	claude := "Do you want to proceed?\n 2. No, and tell Claude what to do differently\n"
	require.True(t, HasWaitingPrompt(claude))
	for program, want := range map[string]bool{
		"claude":                             true,
		"pool-agent":                         false,
		"/usr/local/bin/pool-agent --lane x": false,
		"codex":                              false,
		"sh":                                 false,
	} {
		s := &TmuxSession{program: program}
		require.Equal(t, want, s.hasAutoYesPrompt(claude), program)
	}
	require.True(t, (&TmuxSession{program: "gemini"}).hasAutoYesPrompt("Yes, allow once"))
	require.True(t, (&TmuxSession{program: "aider --x"}).hasAutoYesPrompt("(Y)es/(N)o/(D)on't ask again"))
}

// Screens drawn by Claude Code 2.1.358, copied from the babysitter's test screens
// (Fleet_Runner/tools/babysitter/screens).
func TestHasWaitingPromptOnRealClaudeScreens(t *testing.T) {
	for name, want := range map[string]bool{
		"tool-q3":     true,  // one question
		"q-multi":     true,  // several questions, on one with checkboxes
		"q-second":    true,  // several questions, on the second
		"tool-write":  true,  // a permission prompt
		"setup":       false, // the auto-mode settings page: a question's footer, no question
		"model":       false, // the model picker
		"permissions": false, // the permissions page, which has an "Ask" tab
		"tool-bash":   false, // finished, at its input line
	} {
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("testdata", "claude-2.1.358", name+".txt"))
			require.NoError(t, err)
			require.Equal(t, want, HasWaitingPrompt(string(b)))
		})
	}
}

func TestHasWaitingPromptQuestionBox(t *testing.T) {
	rule := strings.Repeat("─", 60)
	footer := "  ↑/↓ to navigate · enter to select · esc to cancel"
	box := func(rows ...string) string { return strings.Join(rows, "\n") }
	question := box(rule, "  Ask · Layout", "", "  Which layout?", "  ❯ 1. Stacked", "    2. Side by side", "", footer)
	inputLine := box("", rule, "❯ ", rule, "  ⏵⏵ auto mode on (shift+tab to cycle)")

	tests := []struct {
		name    string
		content string
		want    bool
	}{
		{"a question", question, true},
		{"taller than the tail that is searched for other prompts", box(rule, "  Ask · Layout", strings.Repeat("    an option\n", 30), footer), true},
		{"the footer wrapped in a narrow pane", box(rule, "  Ask  Tests  Branch  Submit", "  Which?", "  ↑/↓ to navigate · ←/→ to switch · space to", "  toggle · esc to cancel"), true},
		{"non-breaking spaces", strings.ReplaceAll(question, " ", "\u00a0"), true},
		{"the same footer under another title", box(rule, "  Teach auto mode about your environment?", "  ❯ Continue", footer), false},
		{"a title that only begins with the letters", box(rule, "  Asking for trouble", footer), false},
		{"an older question above a settings page", box(question, rule, "  Teach auto mode about your environment?", footer), false},
		{"no rule above it", box("  Ask · Layout", footer), false},
		{"a question quoted above the input line", question + "\n" + inputLine, false},
		{"only the footer", footer, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, HasWaitingPrompt(tt.content))
		})
	}

	// It marks the agent and nothing more: auto-yes would pick an answer.
	require.False(t, (&TmuxSession{program: "claude"}).hasAutoYesPrompt(question))
}
