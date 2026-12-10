package tmux

import (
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
