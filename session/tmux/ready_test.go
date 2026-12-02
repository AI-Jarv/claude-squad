package tmux

import (
	"claude-squad/cmd/cmd_test"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func screenExec(screen string) cmd_test.MockCmdExec {
	return cmd_test.MockCmdExec{
		RunFunc:    func(cmd *exec.Cmd) error { return nil },
		OutputFunc: func(cmd *exec.Cmd) ([]byte, error) { return []byte(screen), nil },
	}
}

// Item 9: Claude's dialogs draw the ❯ selector, but they are not the input box.
func TestClaudeDialogsAreNotReady(t *testing.T) {
	for _, screen := range []string{
		"Do you trust the files in this folder?\n❯ 1. Yes, proceed\n  2. No, exit",
		"❯ 1. Yes, I trust this folder",
		"new MCP server found\n❯ 1. Use this MCP server",
		"Choose the text style\n❯ 1. Dark mode",
		"Select login method:\n❯ 1. Claude account",
		"Press Enter to continue ❯",
	} {
		s := newTmuxSession("t", "claude", NewMockPtyFactory(t), screenExec(screen))
		require.False(t, s.IsCliReady(), screen)
		require.Equal(t, NotReady, s.WaitReady(1500*time.Millisecond), screen)
	}
	s := newTmuxSession("t", "claude", NewMockPtyFactory(t), screenExec("Claude Code\n❯ "))
	require.True(t, s.IsCliReady())
}

// Item 10: the kind comes from the program word's base name, or from SetKind.
func TestProgramKind(t *testing.T) {
	for program, want := range map[string]string{
		"claude":                           "claude",
		"claude --model x":                 "claude",
		"/usr/local/bin/claude":            "claude",
		"env CLAUDE_CONFIG_DIR=/x claude":  "claude",
		"FOO=1 claude -p":                  "claude",
		"aider --model ollama_chat/gemma3": "aider",
		"codex":                            "codex",
		"pool-agent lane-1":                "",
		"my-claude-wrapper":                "",
		"":                                 "",
	} {
		s := newTmuxSession("t", program, NewMockPtyFactory(t), screenExec(""))
		require.Equal(t, want, s.programKind(), program)
	}

	// A launcher that execs claude is told so.
	s := newTmuxSession("t", "pool-agent lane-1", NewMockPtyFactory(t), screenExec("Do you trust the files in this folder?\n❯ 1. Yes"))
	require.True(t, s.WaitForCliReady(1500*time.Millisecond), "unknown kind: any settled screen counts")
	s.SetKind("claude")
	require.False(t, s.IsCliReady())
	require.Equal(t, NotReady, s.WaitReady(1500*time.Millisecond))
	s.SetKind("")
	require.Equal(t, "", s.programKind())
}

// Item 3: a session that ends while waiting is not a timeout.
func TestWaitReadyReportsAnEndedSession(t *testing.T) {
	exec := cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			if strings.Contains(cmd.String(), "has-session") {
				return fmt.Errorf("can't find session")
			}
			return nil
		},
		OutputFunc: func(cmd *exec.Cmd) ([]byte, error) { return nil, fmt.Errorf("can't find pane") },
	}
	s := newTmuxSession("t", "sleep 1", NewMockPtyFactory(t), exec)
	require.Equal(t, SessionGone, s.WaitReady(5*time.Second))
}

// Item 2.
func TestNormalizePrompt(t *testing.T) {
	require.Equal(t, "a\nb", normalizePrompt("a\r\nb\r\n"))
	require.Equal(t, "a\nb", normalizePrompt("a\rb\n\n\n"))
	require.Equal(t, "  a\n\nb", normalizePrompt("  a\n\nb\n"))
	require.Equal(t, "", normalizePrompt("\r\n"))
}

// Items 2 and 11: one paste, one Enter, and success only when the screen changed.
func TestSubmitPrompt(t *testing.T) {
	old1, old2 := pasteSettle, submitConfirmWait
	pasteSettle, submitConfirmWait = time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { pasteSettle, submitConfirmWait = old1, old2 })

	run := func(changes bool) (log []string, stdin string, err error) {
		captures := 0
		e := cmd_test.MockCmdExec{
			RunFunc: func(cmd *exec.Cmd) error {
				log = append(log, strings.Join(cmd.Args[1:3], " "))
				if cmd.Stdin != nil {
					b := new(strings.Builder)
					buf := make([]byte, 256)
					n, _ := cmd.Stdin.Read(buf)
					b.Write(buf[:n])
					stdin = b.String()
				}
				return nil
			},
			OutputFunc: func(cmd *exec.Cmd) ([]byte, error) {
				if cmd.Args[1] == "capture-pane" {
					captures++
					if changes && captures > 1 {
						return []byte("submitted"), nil
					}
					return []byte("typed"), nil
				}
				log = append(log, strings.Join(cmd.Args[1:3], " "))
				if cmd.Stdin != nil {
					buf := make([]byte, 256)
					n, _ := cmd.Stdin.Read(buf)
					stdin = string(buf[:n])
				}
				return nil, nil
			},
		}
		s := newTmuxSession("t", "x", NewMockPtyFactory(t), e)
		err = s.SubmitPrompt("one\r\ntwo\r\n")
		return
	}

	log, stdin, err := run(true)
	require.NoError(t, err)
	require.Equal(t, "one\ntwo", stdin, "the text goes in whole, CRLF made LF, trailing newline dropped")
	require.Equal(t, []string{"load-buffer -b", "paste-buffer -p", "send-keys -t"}, log, "one load, one paste, one Enter")

	_, _, err = run(false)
	require.ErrorContains(t, err, "screen did not change")

	s := newTmuxSession("t", "x", NewMockPtyFactory(t), screenExec(""))
	require.ErrorContains(t, s.SubmitPrompt(" \n"), "empty")
}

// Item 1: a client under a pty gets a terminal type that works when the environment
// has none, and is otherwise left alone.
func TestWithUsableTerm(t *testing.T) {
	termOf := func(c *exec.Cmd) []string {
		var out []string
		for _, kv := range c.Env {
			if strings.HasPrefix(kv, "TERM=") {
				out = append(out, kv)
			}
		}
		return out
	}
	for _, term := range []string{"", "unknown", "dumb"} {
		t.Setenv("TERM", term)
		require.Equal(t, []string{"TERM=" + fallbackTerm}, termOf(withUsableTerm(exec.Command("tmux"))), "TERM=%q", term)
	}
	t.Setenv("TERM", "screen")
	require.Nil(t, withUsableTerm(exec.Command("tmux")).Env, "a working TERM is not touched")
}
