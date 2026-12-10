package tmux

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The workspace-trust dialog as Claude Code drew it on aidocker, 2026-12-10 (copied from a
// pool babysitter note; the path is redacted there).
const trustDialog = ` /home/istall/.[REDACTED]
 2
 This directory is part of the repository at /home/istall/repos/parking-web.
 Trusting it trusts that whole repository, including its other worktrees and
 subdirectories.
 This session hasn't worked here before. Is this a directory you created or one
 you trust?
 Claude Code'll be able to read, edit, and execute files here. Its skills,
 commands, and agents load and can run commands, and so can the git settings of
 its repository. Your answer holds for this session.
 Security guide
 ❯ No, start without it
   Yes, add it
 enter to confirm · esc to exit`

// The project MCP dialog. Reconstructed from Claude Code's wording (no capture of it was
// to hand), so it is the weaker of the two.
const mcpDialog = ` New MCP server found in .mcp.json: pool-tools

 MCP servers may execute code or access system resources. All tool calls require
 approval.

 ❯ 1. Use this and all future MCP servers in this project
   2. Use this MCP server
   3. Continue without using this MCP server

 Enter to select · Esc to cancel`

func TestHasWaitingPromptStartupDialogs(t *testing.T) {
	require.True(t, HasWaitingPrompt(trustDialog), "trust dialog")
	require.True(t, HasWaitingPrompt(mcpDialog), "MCP dialog")
	// Colour codes and the blank rows below a dialog do not hide it.
	require.True(t, HasWaitingPrompt("\x1b[2m"+strings.ReplaceAll(trustDialog, "❯", "\x1b[1m❯\x1b[0m")+"\n\n\n\n"))
	// Each dialog's footer or heading alone is enough, in either case.
	require.True(t, HasWaitingPrompt("Enter to confirm · Esc to exit"))
	require.True(t, HasWaitingPrompt("Quick safety check: Is this a project you created or one you trust?\n❯ No, exit\n  Yes, I trust this folder"))
	// A started agent that mentions the dialogs in its output, higher up, is not waiting.
	require.False(t, HasWaitingPrompt(trustDialog+"\n"+strings.Repeat("working on it\n", 30)+"❯ \n"))
}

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
