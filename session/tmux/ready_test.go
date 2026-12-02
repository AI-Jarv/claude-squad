package tmux

import (
	"claude-squad/cmd/cmd_test"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var testRule = strings.Repeat("─", 60)

// idleScreen is Claude's real idle screen (captured from a live session), under a
// header line: the input box between two rules, and the footer.
func idleScreen(header string) string {
	return header + "\n" + testRule + "\n❯ \n" + testRule +
		"\n  ⏵⏵ accept edits on (shift+tab to cycle) · gh auth login for PR status"
}

func screenExec(screen string) cmd_test.MockCmdExec {
	return cmd_test.MockCmdExec{
		RunFunc:    func(cmd *exec.Cmd) error { return nil },
		OutputFunc: func(cmd *exec.Cmd) ([]byte, error) { return []byte(screen), nil },
	}
}

// Real screens of Claude Code, and screens that look like them: readiness is the
// input box itself, not a ❯ that is not on a deny-list.
func TestClaudeReadiness(t *testing.T) {
	trust := "Quick safety check: Is this a project you created or one you trust?\n\n" +
		"❯ No, exit\n  Yes, I trust this folder and its repository\n\nEnter to confirm · Esc to cancel"
	permission := testRule + "\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n" + testRule +
		"\n Esc to cancel · Tab to amend"
	// A dialog that is on no list: a numbered selector, and one with neither a number
	// nor the words of a known dialog.
	unlistedNumbered := testRule + "\n Something new?\n ❯ 1. Foo\n   2. Bar\n" + testRule + "\n footer"
	unlistedPlain := "Something new?\n❯ Foo\n  Bar"
	mcp := "New MCP server found in .mcp.json\n\n❯ 1. Use this and all future MCP servers in this project\n  2. Use this MCP server\n  3. Continue without using this MCP server"

	for name, tc := range map[string]struct {
		screen string
		want   bool
	}{
		"idle":                         {idleScreen("Claude Code"), true},
		"idle, with escape codes":      {"\x1b[2m" + testRule + "\x1b[0m\n\x1b[1m❯\x1b[0m \x1b[7m \x1b[0m\n" + testRule + "\n  ? for shortcuts", true},
		"idle, text in the box":        {testRule + "\n❯ half a sentence\n" + testRule + "\n  ? for shortcuts", true},
		"idle, history above":          {"● did a thing\n\n" + idleScreen(""), true},
		"trust dialog":                 {trust, false},
		"permission dialog":            {permission, false},
		"project MCP approval":         {mcp, false},
		"numbered selector not listed": {unlistedNumbered, false},
		"plain selector not listed":    {unlistedPlain, false},
		"starting":                     {"Claude Code is starting...\nLoading plugins", false},
		"bare glyph":                   {"❯ ", false},
		"box without a footer":         {testRule + "\n❯ \n" + testRule, false},
		"box without a lower rule":     {testRule + "\n❯ \nfooter", false},
		"glyph without an upper rule":  {"❯ \n" + testRule + "\nfooter", false},
		"blank":                        {" \n\t\n", false},

		// Round 4, item 10.
		"numbered option inside the rules": {testRule + "\n❯ 1. Foo\n  2. Bar\n" + testRule + "\n  footer", false},
		"numbered option, nbsp after ❯":    {testRule + "\n❯ 1. Foo\n  2. Bar\n" + testRule + "\n  footer", false},
		"idle, dim placeholder":            {testRule + "\n❯ Try \"edit <filepath> to…\"\n" + testRule + "\n  ? for shortcuts", true},
		"idle, nbsp after ❯":               {testRule + "\n❯ \n" + testRule + "\n  ? for shortcuts", true},

		// Round 4, item 1: a label in the box's top border (a named session).
		"idle, named session border": {
			"● output\n" + strings.Repeat("─", 40) + " my-session " + strings.Repeat("─", 10) + "\n❯ \n" + testRule + "\n  ? for shortcuts", true},
		"a label is not a rule when it is most of the line": {
			"─────────── a very long sentence that is mostly words, not a border ──\n❯ \n" + testRule + "\n  ? for shortcuts", false},

		// Round 4, item 2: the conversation above the box may quote anything.
		"transcript quotes esc to cancel":       {"● the guard looks for \"Esc to cancel\" and \"Do you want to proceed?\"\n\n" + idleScreen(""), true},
		"transcript quotes a numbered selector": {"● a dialog shows:\n❯ 1. Yes\n  2. No\n\n" + idleScreen(""), true},
		"transcript quotes a whole old box":     {testRule + "\n❯ 1. Yes\n" + testRule + "\n Esc to cancel\n\n" + idleScreen(""), true},
		"a dialog below a quoted idle box":      {idleScreen("") + "\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel", false},

		// Round 4, item 4: the footer is required for readiness only.
		"no footer yet": {testRule + "\n❯ \n" + testRule, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTmuxSession("t", "claude", NewMockPtyFactory(t), screenExec(tc.screen))
			require.Equal(t, tc.want, s.IsCliReady())
			if !tc.want {
				require.Equal(t, NotReady, s.WaitReady(1500*time.Millisecond))
			}
		})
	}
	// The deny-list is still a second guard on a screen that does have a box: its words
	// in the footer, under the box, are not the conversation.
	t.Run("deny-list under the box", func(t *testing.T) {
		guarded := testRule + "\n❯ \n" + testRule + "\n  Do you want to proceed? Esc to cancel"
		require.False(t, newTmuxSession("t", "claude", NewMockPtyFactory(t), screenExec(guarded)).IsCliReady())
	})
}

// The kind comes from any program word whose base name is a known kind, or from SetKind.
func TestProgramKind(t *testing.T) {
	for program, want := range map[string]string{
		"claude":                          "claude",
		"claude --model x":                "claude",
		"/usr/local/bin/claude":           "claude",
		"env CLAUDE_CONFIG_DIR=/x claude": "claude",
		"FOO=1 claude -p":                 "claude",
		"caffeinate -i claude":            "claude",
		"npx claude":                      "claude",
		"nice -n 10 claude":               "claude",
		"exec claude --continue":          "claude",
		"env X=1 caffeinate -i claude":    "claude",
		"npx -y gemini":                   "gemini",
		// Round 4, item 5: only the executable word counts, never an argument.
		"llm chat -m claude":               "",
		"some-agent --provider claude":     "",
		"cd /work/claude && agent":         "",
		"agent claude":                     "",
		"sh -c claude":                     "",
		"python claude.py":                 "",
		"aider --model claude":             "aider",
		"npx some-tool claude":             "",
		"env X=claude agent":               "",
		"/path/to/codex":                   "codex",
		"env X=1 gemini":                   "gemini",
		"/usr/local/bin/aider --yes":       "aider",
		"aider --model ollama_chat/gemma3": "aider",
		"pool-agent lane-1":                "",
		"pool-agent claude-squad-new":      "",
		"my-claude-wrapper":                "",
		"":                                 "",
	} {
		s := newTmuxSession("t", program, NewMockPtyFactory(t), screenExec(""))
		require.Equal(t, want, s.programKind(), program)
		require.Equal(t, want, KindOf(program, ""), program)
	}

	// A launcher that execs claude is told so.
	dialog := "Do you trust the files in this folder?\n❯ 1. Yes"
	s := newTmuxSession("t", "pool-agent lane-1", NewMockPtyFactory(t), screenExec(dialog))
	require.True(t, s.WaitForCliReady(1500*time.Millisecond), "unknown kind: any settled screen counts")
	s.SetKind("claude")
	require.False(t, s.IsCliReady())
	require.Equal(t, NotReady, s.WaitReady(1500*time.Millisecond))
	s.SetKind("")
	require.Equal(t, "", s.programKind())
}

// Only Claude's ready screen is exact. For aider, gemini and codex a settled screen is
// ready whether or not it ends in `>`, as it was before kinds were recognized by name.
func TestOtherKindsFallBackToAStableScreen(t *testing.T) {
	for _, program := range []string{"/path/to/codex", "env X=1 gemini", "/usr/local/bin/aider --yes", "codex"} {
		s := newTmuxSession("t", program, NewMockPtyFactory(t), screenExec("Welcome to the agent\nType a message below"))
		require.True(t, s.WaitForCliReady(3*time.Second), program)
		require.False(t, s.IsCliReady(), "the `>` predicate itself is unchanged: %s", program)
	}
	s := newTmuxSession("t", "codex", NewMockPtyFactory(t), screenExec("codex\n>"))
	require.True(t, s.IsCliReady())

	require.Equal(t, "claude", KindOf("pool-agent lane", "claude"))
	require.Equal(t, "", KindOf("claude", "opus"), "an explicit value that is not a kind is no kind")
}

// Round 4, item 6: a settled start-up question or option list is not an input prompt,
// for the kinds that are not otherwise checked.
func TestOtherKindsAreNotReadyOnAStartupQuestion(t *testing.T) {
	for name, screen := range map[string]string{
		"aider yes/no":     "Add .aider* to .gitignore (recommended)? (Y)es/(N)o [Yes]:",
		"yes/no brackets":  "Continue? [y/N]",
		"yes/no words":     "Do you trust this directory? (yes/no)",
		"numbered options": "How do you want to sign in?\n❯ 1. Sign in with ChatGPT\n  2. Use an API key",
		"plain numbering":  "Pick one:\n1. First\n2. Second\n",
		"with escapes":     "\x1b[1mTrust this folder?\x1b[0m\n \x1b[36m❯\x1b[0m 1. Yes\n   2. No",
	} {
		for _, program := range []string{"aider", "gemini", "codex"} {
			t.Run(program+" "+name, func(t *testing.T) {
				t.Parallel()
				s := newTmuxSession("t", program, NewMockPtyFactory(t), screenExec(screen))
				require.Equal(t, NotReady, s.WaitReady(1500*time.Millisecond))
			})
		}
	}
	// One numbered line, or a numbered line in a sentence, is not a list.
	for _, screen := range []string{"Step 1. is done\nready", "Model: gpt-5\nType a message"} {
		s := newTmuxSession("t", "codex", NewMockPtyFactory(t), screenExec(screen))
		require.Equal(t, Ready, s.WaitReady(3*time.Second), screen)
	}
	// The unknown kind keeps its old rule: the stand-in of a test is not guarded.
	s := newTmuxSession("t", "my-agent", NewMockPtyFactory(t), screenExec("Continue? [y/N]"))
	require.Equal(t, Ready, s.WaitReady(3*time.Second))
}

// Round 4, item 3: "esc to interrupt" counts only in the footer, under the box.
func TestClaudeBusyReadsTheFooterOnly(t *testing.T) {
	require.True(t, claudeBusy(boxScreen("", "esc to interrupt")))
	require.True(t, claudeBusy(boxScreen("", "✻ Working… (12s · esc to interrupt)")))
	require.False(t, claudeBusy(boxScreen("", "? for shortcuts")))
	require.False(t, claudeBusy("● I will show \"esc to interrupt\" when it works\n"+boxScreen("", "? for shortcuts")))
	require.False(t, claudeBusy(boxScreen("esc to interrupt", "? for shortcuts")), "not in the box")
	require.False(t, claudeBusy("esc to interrupt"), "no box")
}

// Item 3: a session that ends while waiting is not a timeout.
func TestWaitReadyReportsAnEndedSession(t *testing.T) {
	gone := cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			if strings.Contains(cmd.String(), "has-session") {
				return fmt.Errorf("can't find session")
			}
			return nil
		},
		OutputFunc: func(cmd *exec.Cmd) ([]byte, error) { return nil, fmt.Errorf("can't find pane") },
	}
	s := newTmuxSession("t", "sleep 1", NewMockPtyFactory(t), gone)
	require.Equal(t, SessionGone, s.WaitReady(5*time.Second))
}

// The session ends during the last poll: the pane still reads, so the loop sees no
// error, and only the look at the deadline finds it gone.
func TestWaitReadyChecksTheSessionBeforeReportingNotReady(t *testing.T) {
	var mu sync.Mutex
	checks := 0
	e := cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error {
			if strings.Contains(cmd.String(), "has-session") {
				mu.Lock()
				defer mu.Unlock()
				checks++
				return fmt.Errorf("can't find session")
			}
			return nil
		},
		OutputFunc: func(cmd *exec.Cmd) ([]byte, error) { return []byte("still drawing"), nil },
	}
	s := newTmuxSession("t", "claude", NewMockPtyFactory(t), e)
	require.Equal(t, SessionGone, s.WaitReady(600*time.Millisecond))
	mu.Lock()
	require.Equal(t, 1, checks)
	mu.Unlock()
}

func TestNormalizePrompt(t *testing.T) {
	require.Equal(t, "a\nb", normalizePrompt("a\r\nb\r\n"))
	require.Equal(t, "a\nb", normalizePrompt("a\rb\n\n\n"))
	require.Equal(t, "  a\n\nb", normalizePrompt("  a\n\nb\n"))
	require.Equal(t, "", normalizePrompt("\r\n"))
}

// submitMock plays a pane. Before Enter is sent, the n-th capture shows before[n]; after
// it, after[n] (in both, the last one repeats). The tmux commands run and the text
// loaded are recorded.
type submitMock struct {
	mu       sync.Mutex
	before   []string
	beforeFn func(capture int) string // if set, the screen before Enter by capture number
	after    []string
	entered  bool
	captures int
	log      []string
	loaded   string
}

func pick(screens []string, n int) string {
	if n >= len(screens) {
		n = len(screens) - 1
	}
	return screens[n]
}

func (m *submitMock) exec() cmd_test.MockCmdExec {
	afterN := 0
	return cmd_test.MockCmdExec{
		RunFunc: func(cmd *exec.Cmd) error { return nil },
		OutputFunc: func(cmd *exec.Cmd) ([]byte, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if cmd.Args[1] == "capture-pane" {
				if m.entered {
					afterN++
					return []byte(pick(m.after, afterN-1)), nil
				}
				m.captures++
				if m.beforeFn != nil {
					return []byte(m.beforeFn(m.captures)), nil
				}
				return []byte(pick(m.before, m.captures-1)), nil
			}
			if cmd.Args[1] == "send-keys" {
				m.entered = true
			}
			m.log = append(m.log, strings.Join(cmd.Args[1:3], " "))
			if cmd.Stdin != nil {
				buf := make([]byte, 256)
				n, _ := cmd.Stdin.Read(buf)
				m.loaded = string(buf[:n])
			}
			return nil, nil
		},
	}
}

func fastSubmit(t *testing.T) {
	a, b, c := pasteSettle, pasteSettleMax, submitConfirmWait
	pasteSettle, pasteSettleMax, submitConfirmWait = 150*time.Millisecond, 600*time.Millisecond, 400*time.Millisecond
	t.Cleanup(func() { pasteSettle, pasteSettleMax, submitConfirmWait = a, b, c })
}

func boxScreen(inBox, footer string) string {
	return "● earlier output\n" + testRule + "\n❯ " + inBox + "\n" + testRule + "\n  " + footer
}

// Items 2 and 11 (round 2) and 2 (round 3): one load, one paste, one Enter; for Claude
// the submission is read from the input box and the working indicator, not from any
// change of the screen.
func TestSubmitPromptClaude(t *testing.T) {
	fastSubmit(t)
	pasted := boxScreen("one", "? for shortcuts")
	// The box emptied and the footer does not say the agent is working: the empty
	// box is the only evidence, so this cannot pass on "esc to interrupt".
	emptied := boxScreen("", "? for shortcuts")

	t.Run("confirmed: the box no longer holds the text", func(t *testing.T) {
		m := &submitMock{before: []string{pasted}, after: []string{emptied}}
		s := newTmuxSession("t", "claude", NewMockPtyFactory(t), m.exec())
		confirmed, err := s.SubmitPrompt("one\r\ntwo\r\n")
		require.NoError(t, err)
		require.True(t, confirmed)
		require.Equal(t, "one\ntwo", m.loaded, "the text goes in whole, CRLF made LF, trailing newline dropped")
		require.Equal(t, []string{"load-buffer -b", "paste-buffer -p", "send-keys -t"}, m.log)
	})
	t.Run("confirmed: the working indicator appears", func(t *testing.T) {
		m := &submitMock{before: []string{pasted}, after: []string{boxScreen("one", "esc to interrupt")}}
		s := newTmuxSession("t", "claude", NewMockPtyFactory(t), m.exec())
		confirmed, err := s.SubmitPrompt("one")
		require.NoError(t, err)
		require.True(t, confirmed)
	})
	t.Run("a screen that changes for another reason is not a submission", func(t *testing.T) {
		// The box still holds the text, and nothing says the agent is working: only a
		// clock changed.
		m := &submitMock{before: []string{pasted}, after: []string{boxScreen("one", "? for shortcuts 12:00"), boxScreen("one", "? for shortcuts 12:01")}}
		s := newTmuxSession("t", "claude", NewMockPtyFactory(t), m.exec())
		confirmed, err := s.SubmitPrompt("one")
		require.ErrorContains(t, err, "still holds it")
		require.False(t, confirmed)
	})
	t.Run("a paste that was never seen in the box cannot be confirmed by an empty box", func(t *testing.T) {
		m := &submitMock{before: []string{boxScreen("", "? for shortcuts")}, after: []string{boxScreen("", "? for shortcuts")}}
		s := newTmuxSession("t", "claude", NewMockPtyFactory(t), m.exec())
		_, err := s.SubmitPrompt("one")
		require.Error(t, err)
	})
	t.Run("Claude's placeholder for a long paste counts as the text", func(t *testing.T) {
		placeholder := boxScreen("[Pasted text #1 +12 lines]", "? for shortcuts")
		// Still there after Enter, and the agent is not working: not submitted.
		m := &submitMock{before: []string{placeholder}, after: []string{placeholder}}
		s := newTmuxSession("t", "claude", NewMockPtyFactory(t), m.exec())
		confirmed, err := s.SubmitPrompt("a\nb")
		require.ErrorContains(t, err, "still holds it")
		require.False(t, confirmed)

		// Gone after Enter, with no "esc to interrupt": the placeholder was what showed
		// the text, so its going is the submission.
		m = &submitMock{before: []string{placeholder}, after: []string{boxScreen("", "? for shortcuts")}}
		s = newTmuxSession("t", "claude", NewMockPtyFactory(t), m.exec())
		confirmed, err = s.SubmitPrompt("a\nb")
		require.NoError(t, err)
		require.True(t, confirmed)
	})
	t.Run("esc to interrupt in the conversation is not the agent working", func(t *testing.T) {
		quoted := "● the footer says \"esc to interrupt\"\n" + pasted
		m := &submitMock{before: []string{quoted}, after: []string{quoted}}
		s := newTmuxSession("t", "claude", NewMockPtyFactory(t), m.exec())
		_, err := s.SubmitPrompt("one")
		require.ErrorContains(t, err, "still holds it")
	})
	t.Run("Enter waits for the screen to settle after the paste", func(t *testing.T) {
		// The box keeps changing while Claude takes the paste in; Enter must come after.
		m := &submitMock{
			before: []string{boxScreen("o", "x"), boxScreen("on", "x"), boxScreen("one", "x")},
			after:  []string{boxScreen("", "x")},
		}
		s := newTmuxSession("t", "claude", NewMockPtyFactory(t), m.exec())
		confirmed, err := s.SubmitPrompt("one")
		require.NoError(t, err)
		require.True(t, confirmed)
		require.GreaterOrEqual(t, m.captures, 5, "it polled until the screen was still, then pressed Enter")
	})
}

// For a kind with no exact signal the weaker check stays, and says it is weak.
func TestSubmitPromptOtherKinds(t *testing.T) {
	fastSubmit(t)
	m := &submitMock{before: []string{"typed"}, after: []string{"output"}}
	s := newTmuxSession("t", "my-agent", NewMockPtyFactory(t), m.exec())
	confirmed, err := s.SubmitPrompt("hi")
	require.NoError(t, err)
	require.False(t, confirmed, "a change of the screen is not proof")

	m = &submitMock{before: []string{"typed"}, after: []string{"typed"}}
	s = newTmuxSession("t", "my-agent", NewMockPtyFactory(t), m.exec())
	_, err = s.SubmitPrompt("hi")
	require.ErrorContains(t, err, "did not change")

	// Round 4, item 7: a screen that never settles makes "it changed" worthless. Enter
	// is not pressed, and the error says the text may be in the box.
	m = &submitMock{beforeFn: func(n int) string { return fmt.Sprintf("spinner %d", n) }, after: []string{"output"}}
	s = newTmuxSession("t", "my-agent", NewMockPtyFactory(t), m.exec())
	confirmed, err = s.SubmitPrompt("hi")
	require.ErrorContains(t, err, "did not settle")
	require.False(t, confirmed)
	require.False(t, m.entered, "Enter was not pressed")
	require.Equal(t, []string{"load-buffer -b", "paste-buffer -p"}, m.log)

	// The change must come after Enter: the baseline is a capture taken just before it.
	// Here the screen changes between the settled capture and that one, and then stays.
	// (With no settle time the first capture is the settled one.)
	pasteSettle = 0
	m = &submitMock{before: []string{"A", "B"}, after: []string{"B"}}
	s = newTmuxSession("t", "my-agent", NewMockPtyFactory(t), m.exec())
	_, err = s.SubmitPrompt("hi")
	require.ErrorContains(t, err, "did not change", "a change before Enter is not a submission")

	_, err = newTmuxSession("t", "x", NewMockPtyFactory(t), screenExec("")).SubmitPrompt(" \n")
	require.ErrorContains(t, err, "empty")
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
