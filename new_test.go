package main

import (
	"bytes"
	"claude-squad/config"
	"claude-squad/session"
	"claude-squad/session/git"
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
	ready   bool
	sendErr error
	sent    []string
	waited  time.Duration
}

func (f *fakeAgent) WaitForCliReady(d time.Duration) bool { f.waited = d; return f.ready }
func (f *fakeAgent) SendPrompt(p string) error {
	f.sent = append(f.sent, p)
	return f.sendErr
}
func (f *fakeAgent) Summary() newSummary {
	return newSummary{Title: "lane", Session: "claudesquad_lane", Branch: "b/lane", Worktree: "/wt/lane"}
}

type harness struct {
	agent     *fakeAgent
	createErr error
	got       []session.CreateOptions
	out       bytes.Buffer
}

func (h *harness) deps() newDeps {
	return newDeps{
		create: func(o session.CreateOptions) (newAgent, error) {
			h.got = append(h.got, o)
			if h.createErr != nil {
				return nil, h.createErr
			}
			return h.agent, nil
		},
		program: func(flag string) string { return "prog:" + flag },
		stdout:  &h.out,
	}
}

func opts() newOptions { return newOptions{title: "lane", readyTimeout: 30} }

func TestNewExitCodes(t *testing.T) {
	t.Run("0 created, no prompt", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}}
		err := runNew(opts(), "/repo", h.deps())
		assert.Equal(t, 0, exitCode(err))
		assert.Empty(t, h.agent.sent)
		assert.Equal(t, "lane\tclaudesquad_lane\tb/lane\t/wt/lane\n", h.out.String())
	})
	t.Run("0 created, prompt sent", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{ready: true}}
		o := opts()
		o.prompt = "do it"
		o.readyTimeout = 7
		assert.Equal(t, 0, exitCode(runNew(o, "/repo", h.deps())))
		assert.Equal(t, []string{"do it"}, h.agent.sent)
		assert.Equal(t, 7*time.Second, h.agent.waited)
	})
	t.Run("1 not created", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{}, createErr: errors.New("boom")}
		err := runNew(opts(), "/repo", h.deps())
		assert.Equal(t, 1, exitCode(err))
		assert.Empty(t, h.out.String(), "nothing is printed for a creation that failed")
	})
	t.Run("2 not ready: nothing sent, result still printed", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{ready: false}}
		o := opts()
		o.prompt = "do it"
		err := runNew(o, "/repo", h.deps())
		assert.Equal(t, 2, exitCode(err))
		assert.Empty(t, h.agent.sent)
		assert.NotEmpty(t, h.out.String())
	})
	t.Run("3 send failed part-way", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{ready: true, sendErr: errors.New("pty closed")}}
		o := opts()
		o.prompt = "do it"
		err := runNew(o, "/repo", h.deps())
		assert.Equal(t, 3, exitCode(err))
		assert.Contains(t, err.Error(), "do not retry blindly")
		assert.NotEmpty(t, h.out.String())
	})
}

func TestNewRefusalsAreExit1(t *testing.T) {
	cases := map[string]struct {
		err  error
		want string
	}{
		"existing title":  {session.ErrTitleExists, "already exists"},
		"orphan session":  {fmt.Errorf("%w: claudesquad_lane", session.ErrSessionExists), "not adopted"},
		"existing branch": {fmt.Errorf("x: %w", git.ErrBranchExists), "--branch"},
		"cap":             {session.ErrInstanceLimit, "limit"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := &harness{agent: &fakeAgent{}, createErr: c.err}
			o := opts()
			o.prompt = "p"
			err := runNew(o, "/repo", h.deps())
			assert.Equal(t, 1, exitCode(err))
			assert.ErrorIs(t, err, c.err)
			assert.Contains(t, err.Error(), c.want)
			assert.Empty(t, h.agent.sent)
		})
	}
}

func TestNewArgumentHandling(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "p.txt")
	require.NoError(t, os.WriteFile(file, []byte("from file\nline two"), 0o600))
	empty := filepath.Join(dir, "empty.txt")
	require.NoError(t, os.WriteFile(empty, []byte(" \n"), 0o600))

	bad := map[string]newOptions{
		"no title":       {readyTimeout: 30},
		"blank title":    {title: "  ", readyTimeout: 30},
		"both prompts":   {title: "a", prompt: "x", promptFile: file, readyTimeout: 30},
		"zero timeout":   {title: "a", readyTimeout: 0},
		"missing file":   {title: "a", promptFile: filepath.Join(dir, "nope"), readyTimeout: 30},
		"empty file":     {title: "a", promptFile: empty, readyTimeout: 30},
		"negative delay": {title: "a", readyTimeout: -1},
	}
	for name, o := range bad {
		t.Run(name, func(t *testing.T) {
			h := &harness{agent: &fakeAgent{ready: true}}
			err := runNew(o, "/repo", h.deps())
			assert.Equal(t, 1, exitCode(err))
			assert.Empty(t, h.got, "nothing is created for bad arguments")
		})
	}

	t.Run("prompt file is sent whole", func(t *testing.T) {
		h := &harness{agent: &fakeAgent{ready: true}}
		o := newOptions{title: "lane", promptFile: file, readyTimeout: 30}
		require.NoError(t, runNew(o, "/repo", h.deps()))
		assert.Equal(t, []string{"from file\nline two"}, h.agent.sent)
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
