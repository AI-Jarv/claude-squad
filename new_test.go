package main

import (
	"bytes"
	"claude-squad/config"
	"claude-squad/session"
	"claude-squad/session/git"
	"claude-squad/session/tmux"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAgent stands in for a started instance.
type fakeAgent struct {
	state      tmux.ReadyState
	submitErr  error
	submitted  []string
	waited     time.Duration
	kind       string
	released   int
	waitPanics bool
	// unconfirmed makes a send succeed without the agent showing that it took the text.
	unconfirmed bool
}

func (f *fakeAgent) WaitReady(d time.Duration) tmux.ReadyState {
	f.waited = d
	if f.waitPanics {
		panic("boom")
	}
	return f.state
}
func (f *fakeAgent) SubmitPrompt(p string) (bool, error) {
	f.submitted = append(f.submitted, p)
	return !f.unconfirmed, f.submitErr
}
func (f *fakeAgent) SetAgentKind(k string) { f.kind = k }
func (f *fakeAgent) Release() error        { f.released++; return nil }
func (f *fakeAgent) Summary() newSummary {
	return newSummary{Title: "lane", Session: "claudesquad_lane", Branch: "b/lane", Worktree: "/wt/lane"}
}

type harness struct {
	agent        *fakeAgent
	createErr    error
	createPanics bool
	got          []session.CreateOptions
	limit        int // instance_limit; zero is the default
	out, errOut  bytes.Buffer
}

func (h *harness) deps() newDeps {
	return newDeps{
		create: func(o session.CreateOptions) (newAgent, error) {
			h.got = append(h.got, o)
			if h.createPanics {
				panic("boom")
			}
			if h.createErr != nil {
				return nil, h.createErr
			}
			return h.agent, nil
		},
		program: func(flag string) string { return "prog:" + flag },
		limit:   h.limit,
		stdout:  &h.out,
		stderr:  &h.errOut,
	}
}

func opts() newOptions { return newOptions{title: "lane", readyTimeout: 30} }

func withPrompt(o newOptions, p string) newOptions {
	o.prompt, o.promptSet = p, true
	return o
}

func TestNewExitCodes(t *testing.T) {
	t.Run("0 created, no prompt", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}}
		assert.Equal(t, 0, exitCode(runNew(opts(), "/repo", h.deps())))
		assert.Empty(t, h.agent.submitted)
		assert.Equal(t, "lane\tclaudesquad_lane\tb/lane\t/wt/lane\n", h.out.String())
		assert.Equal(t, 1, h.agent.released, "the session is let go whichever way it ends")
	})
	t.Run("0 created, prompt sent", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{state: tmux.Ready}}
		o := withPrompt(opts(), "do it")
		o.readyTimeout = 7
		o.agentKind = "claude"
		assert.Equal(t, 0, exitCode(runNew(o, "/repo", h.deps())))
		assert.Equal(t, []string{"do it"}, h.agent.submitted)
		assert.Equal(t, 7*time.Second, h.agent.waited)
		assert.Equal(t, "claude", h.agent.kind)
		assert.Equal(t, 1, h.agent.released)
	})
	t.Run("1 not created", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}, createErr: errors.New("boom")}
		assert.Equal(t, 1, exitCode(runNew(opts(), "/repo", h.deps())))
		assert.Empty(t, h.out.String(), "nothing is printed for a creation that failed")
		assert.Equal(t, 0, h.agent.released)
	})
	t.Run("2 not ready: nothing sent, result still printed", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{state: tmux.NotReady}}
		err := runNew(withPrompt(opts(), "do it"), "/repo", h.deps())
		assert.Equal(t, 2, exitCode(err))
		assert.Empty(t, h.agent.submitted)
		assert.NotEmpty(t, h.out.String())
		assert.Equal(t, 1, h.agent.released)
	})
	t.Run("3 the session ended: not retryable, not 2", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{state: tmux.SessionGone}}
		err := runNew(withPrompt(opts(), "do it"), "/repo", h.deps())
		assert.Equal(t, 3, exitCode(err))
		assert.Contains(t, err.Error(), "will not work")
		assert.Empty(t, h.agent.submitted)
	})
	t.Run("3 send failed or unconfirmed", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{state: tmux.Ready, submitErr: errors.New("screen did not change")}}
		err := runNew(withPrompt(opts(), "do it"), "/repo", h.deps())
		assert.Equal(t, 3, exitCode(err))
		assert.Contains(t, err.Error(), "do not retry blindly")
		assert.Contains(t, err.Error(), "screen did not change")
		assert.Equal(t, 1, h.agent.released)
	})
}

func TestNewUnconfirmedSendIsSaidOnStderr(t *testing.T) {
	h := &harness{agent: &fakeAgent{state: tmux.Ready, unconfirmed: true}}
	assert.Equal(t, 0, exitCode(runNew(withPrompt(opts(), "one line"), "/repo", h.deps())))
	assert.Contains(t, h.errOut.String(), "unconfirmed")

	h = &harness{agent: &fakeAgent{state: tmux.Ready}}
	assert.Equal(t, 0, exitCode(runNew(withPrompt(opts(), "one line"), "/repo", h.deps())))
	assert.Empty(t, h.errOut.String(), "a confirmed send says nothing")
}

// Several lines reach a program that has not asked for bracketed paste as several
// messages. The kind is known from the program and --agent-kind, so this is refused as
// a bad argument, before anything is created.
func TestNewMultiLinePromptToUnknownKindIsRefusedBeforeCreation(t *testing.T) {
	h := &harness{agent: &fakeAgent{state: tmux.Ready}}
	err := runNew(withPrompt(opts(), "one\ntwo"), "/repo", h.deps())
	assert.Equal(t, 1, exitCode(err))
	assert.Contains(t, err.Error(), "--agent-kind")
	assert.Contains(t, err.Error(), "not created")
	assert.Empty(t, h.got, "nothing is created")
	assert.Empty(t, h.out.String())

	// A trailing newline alone is not several lines.
	h = &harness{agent: &fakeAgent{state: tmux.Ready}}
	assert.Equal(t, 0, exitCode(runNew(withPrompt(opts(), "one\n"), "/repo", h.deps())))

	// A kind given with --agent-kind, or read from the program, takes several lines.
	for _, kind := range []string{"claude", "codex", "aider", "gemini"} {
		h = &harness{agent: &fakeAgent{state: tmux.Ready}}
		o := withPrompt(opts(), "one\ntwo")
		o.agentKind = kind
		assert.Equal(t, 0, exitCode(runNew(o, "/repo", h.deps())), kind)
	}
	h = &harness{agent: &fakeAgent{state: tmux.Ready}}
	d := h.deps()
	d.program = func(string) string { return "caffeinate -i claude" }
	assert.Equal(t, 0, exitCode(runNew(withPrompt(opts(), "one\ntwo"), "/repo", d)))

	// Without a prompt the kind does not matter.
	h = &harness{agent: &fakeAgent{}}
	assert.Equal(t, 0, exitCode(runNew(opts(), "/repo", h.deps())))
}

// A write error on standard output after creation is a warning, not exit 1.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("closed pipe") }

func TestNewAfterCreationNeverExit1(t *testing.T) {
	h := &harness{agent: &fakeAgent{state: tmux.Ready}}
	d := h.deps()
	d.stdout = brokenWriter{}
	err := runNew(withPrompt(opts(), "do it"), "/repo", d)
	assert.Equal(t, 0, exitCode(err), "the prompt is still sent")
	assert.Equal(t, []string{"do it"}, h.agent.submitted)
	assert.Contains(t, h.errOut.String(), "could not be printed")
	assert.Contains(t, h.errOut.String(), "closed pipe")
}

func TestNewPanicIsNotExit2(t *testing.T) {
	t.Run("before creation: 1", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}, createPanics: true}
		assert.Equal(t, 1, exitCode(runNew(opts(), "/repo", h.deps())))
	})
	t.Run("after creation: 3", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{waitPanics: true}}
		err := runNew(withPrompt(opts(), "do it"), "/repo", h.deps())
		assert.Equal(t, 3, exitCode(err))
		assert.Equal(t, 1, h.agent.released, "released even on a panic")
	})
}

func TestNewRefusalsAreExit1(t *testing.T) {
	// want is text that describeCreateError adds: it is not in the error it wraps.
	cases := map[string]struct {
		err  error
		want string
	}{
		"existing title":  {session.ErrTitleExists, "choose another --title"},
		"orphan session":  {fmt.Errorf("%w: claudesquad_lane", session.ErrSessionExists), "not adopted"},
		"existing branch": {fmt.Errorf("x: %w", git.ErrBranchExists), "pass --branch"},
		"cap":             {session.ErrInstanceLimit, "at most 10"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := &harness{agent: &fakeAgent{}, createErr: c.err}
			err := runNew(withPrompt(opts(), "p"), "/repo", h.deps())
			assert.Equal(t, 1, exitCode(err))
			assert.ErrorIs(t, err, c.err)
			assert.NotContains(t, c.err.Error(), c.want, "the check must be on the added text")
			assert.Contains(t, err.Error(), c.want)
			assert.Len(t, h.got, 1, "the creation routine was asked once")
			assert.Empty(t, h.out.String())
			assert.Equal(t, 0, h.agent.released, "nothing was created to release")
		})
	}
}

// The limit is the instance_limit setting, and the refusal names it.
func TestNewUsesTheConfiguredInstanceLimit(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}, limit: 40}
		require.NoError(t, runNew(opts(), "/repo", h.deps()))
		require.Len(t, h.got, 1)
		assert.Equal(t, 40, h.got[0].Limit)
	})
	t.Run("not set means the default", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}}
		require.NoError(t, runNew(opts(), "/repo", h.deps()))
		assert.Equal(t, 10, h.got[0].Limit)
	})
	t.Run("the refusal names the setting and the limit", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}, limit: 40, createErr: session.ErrInstanceLimit}
		err := runNew(opts(), "/repo", h.deps())
		assert.Equal(t, 1, exitCode(err))
		assert.Contains(t, err.Error(), "instance_limit")
		assert.Contains(t, err.Error(), "at most 40")
	})
}

func TestNewArgumentHandling(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "p.txt")
	require.NoError(t, os.WriteFile(file, []byte("from file\nline two"), 0o600))
	empty := filepath.Join(dir, "empty.txt")
	require.NoError(t, os.WriteFile(empty, []byte(" \n"), 0o600))

	bad := map[string]newOptions{
		"no title":         {readyTimeout: 30},
		"blank title":      {title: "  ", readyTimeout: 30},
		"title with tab":   {title: "a\tb", readyTimeout: 30},
		"title with LF":    {title: "a\nb", readyTimeout: 30},
		"title with CR":    {title: "a\rb", readyTimeout: 30},
		"both prompts":     {title: "a", prompt: "x", promptSet: true, promptFile: file, promptFileSet: true, readyTimeout: 30},
		"zero timeout":     {title: "a", readyTimeout: 0},
		"negative timeout": {title: "a", readyTimeout: -1},
		"missing file":     {title: "a", promptFile: filepath.Join(dir, "nope"), promptFileSet: true, readyTimeout: 30},
		"empty file":       {title: "a", promptFile: empty, promptFileSet: true, readyTimeout: 30},
		"blank prompt":     {title: "a", prompt: " \n", promptSet: true, readyTimeout: 30},
		"given empty":      {title: "a", prompt: "", promptSet: true, readyTimeout: 30},
		"empty file name":  {title: "a", promptFile: "", promptFileSet: true, readyTimeout: 30},
		"unknown kind":     {title: "a", agentKind: "opus", readyTimeout: 30},
		"kind with prompt": {title: "a", agentKind: "x", prompt: "p", promptSet: true, readyTimeout: 30},
	}
	for name, o := range bad {
		t.Run(name, func(t *testing.T) {
			h := &harness{agent: &fakeAgent{state: tmux.Ready}}
			err := runNew(o, "/repo", h.deps())
			assert.Equal(t, 1, exitCode(err))
			assert.Empty(t, h.got, "nothing is created for bad arguments")
		})
	}

	t.Run("prompt file is sent whole", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{state: tmux.Ready}}
		o := newOptions{title: "lane", promptFile: file, promptFileSet: true, readyTimeout: 30, agentKind: "claude"}
		require.NoError(t, runNew(o, "/repo", h.deps()))
		assert.Equal(t, []string{"from file\nline two"}, h.agent.submitted)
	})
	t.Run("options reach the creation routine", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}}
		o := newOptions{title: "lane", program: "x", branch: "feat", readyTimeout: 30}
		require.NoError(t, runNew(o, "/repo", h.deps()))
		require.Len(t, h.got, 1)
		assert.Equal(t, "lane", h.got[0].Title)
		assert.Equal(t, "/repo", h.got[0].Path)
		assert.Equal(t, "prog:x", h.got[0].Program)
		assert.Equal(t, "feat", h.got[0].Branch)
		assert.False(t, h.got[0].AutoYes, "--autoyes is not offered")
		assert.Equal(t, 10, h.got[0].Limit)
	})
	t.Run("json output", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}}
		o := opts()
		o.json = true
		require.NoError(t, runNew(o, "/repo", h.deps()))
		var s newSummary
		require.NoError(t, json.Unmarshal(h.out.Bytes(), &s))
		assert.Equal(t, newSummary{"lane", "claudesquad_lane", "b/lane", "/wt/lane"}, s)
		assert.Equal(t, 1, strings.Count(h.out.String(), "\n"))
	})
}

func TestResolveProgram(t *testing.T) {
	cfg := &config.Config{
		DefaultProgram: "fast",
		Profiles:       []config.Profile{{Name: "fast", Program: "claude --x"}, {Name: "slow", Program: "aider"}},
	}
	assert.Equal(t, "claude --x", resolveProgram(cfg, ""))
	assert.Equal(t, "aider", resolveProgram(cfg, "slow"))
	assert.Equal(t, "my-agent --flag", resolveProgram(cfg, "my-agent --flag"))
}

func TestExitCode(t *testing.T) {
	assert.Equal(t, 0, exitCode(nil))
	assert.Equal(t, 1, exitCode(errors.New("plain")))
	assert.Equal(t, 3, exitCode(fmt.Errorf("wrapped: %w", &exitError{3, errors.New("x")})))
}
