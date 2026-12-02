package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// standInAgent is a shell script that stands in for an agent: it asks for bracketed
// paste, prints a prompt, and logs each message it receives as MSG[...], a pasted
// message with its lines joined by "|". A line that comes outside a paste is a
// message of its own, which is how a prompt sent line by line shows.
const standInAgent = `#!/bin/bash
LOG=__LOG__
printf '\033[?2004h'
echo "stand-in agent ready"
printf '> '
buf=""; inpaste=0
while IFS= read -r line; do
  line=${line//$'\r'/}
  if [[ $line == *$'\033[200~'* ]]; then inpaste=1; line=${line//$'\033[200~'/}; fi
  if (( inpaste )); then
    if [[ $line == *$'\033[201~'* ]]; then
      line=${line//$'\033[201~'/}; buf+="$line"; inpaste=0
      echo "MSG[$buf]" >> "$LOG"; echo "got message"; printf '> '; buf=""
    else
      buf+="$line|"
    fi
  else
    echo "MSG[$line]" >> "$LOG"; echo "got message"; printf '> '
  fi
done
`

// world is a throw-away HOME, tmux server and git repository, and the stand-in agents.
type world struct {
	t    *testing.T
	home string
	repo string
	log  string
}

// newWorld isolates everything `new` touches: HOME (config, state, worktrees), the
// tmux socket (TMUX_TMPDIR, with TMUX cleared so the one the test runs in is not
// used), and the working directory. It kills its tmux server at the end.
func newWorld(t *testing.T, term string, termSet bool) *world {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs tmux")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	root := t.TempDir()
	w := &world{t: t, home: filepath.Join(root, "home"), repo: filepath.Join(root, "repo"), log: filepath.Join(root, "agent.log")}
	for _, d := range []string{w.home, w.repo, filepath.Join(root, "tmux")} {
		require.NoError(t, os.MkdirAll(d, 0o700))
	}
	t.Setenv("HOME", w.home)
	t.Setenv("TMUX_TMPDIR", filepath.Join(root, "tmux"))
	t.Setenv("TMUX", "")
	if termSet {
		t.Setenv("TERM", term)
	} else {
		t.Setenv("TERM", "x")
		require.NoError(t, os.Unsetenv("TERM"))
	}
	t.Cleanup(func() {
		kill := exec.Command("tmux", "kill-server")
		kill.Env = os.Environ()
		_ = kill.Run()
	})

	git := func(args ...string) {
		c := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		c.Dir = w.repo
		out, err := c.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "init")

	old, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(w.repo))
	t.Cleanup(func() { _ = os.Chdir(old) })
	return w
}

// script writes a stand-in agent and returns the program string that runs it.
func (w *world) script(body string) string {
	p := filepath.Join(filepath.Dir(w.repo), "agent.sh")
	body = strings.ReplaceAll(body, "__LOG__", w.log)
	require.NoError(w.t, os.WriteFile(p, []byte(body), 0o700))
	return "bash " + p
}

func (w *world) messages() []string {
	b, err := os.ReadFile(w.log)
	if err != nil {
		return nil
	}
	if strings.TrimSpace(string(b)) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// run drives the `new` command through cobra, as main would. It returns what the
// command wrote to its standard output and error, what leaked to the process's own
// standard output, and the exit status.
func (w *world) run(args ...string) (stdout, stderr, leaked string, code int) {
	w.t.Helper()
	oldOut := os.Stdout
	r, pw, err := os.Pipe()
	require.NoError(w.t, err)
	os.Stdout = pw
	var out, errb bytes.Buffer
	cmd := newNewCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs(args)
	runErr := cmd.Execute()
	os.Stdout = oldOut
	require.NoError(w.t, pw.Close())
	l, _ := io.ReadAll(r)
	// main prints the returned error on standard error; so does this.
	if runErr != nil {
		errb.WriteString(runErr.Error() + "\n")
	}
	return out.String(), errb.String(), string(l), exitCode(runErr)
}

func (w *world) sessions() string {
	c := exec.Command("tmux", "list-sessions", "-F", "#{session_name}")
	c.Env = os.Environ()
	out, _ := c.Output()
	return string(out)
}

func TestNewCommandEndToEnd(t *testing.T) {
	binName = "claude-squad"

	// Items 1 and 2 and 4: no usable terminal type, a multi-line prompt from a file with
	// CRLF line ends, and --json.
	for name, term := range map[string]struct {
		value string
		set   bool
	}{
		"TERM unset":   {"", false},
		"TERM unknown": {"unknown", true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, term.value, term.set)
			promptFile := filepath.Join(t.TempDir(), "prompt.txt")
			require.NoError(t, os.WriteFile(promptFile, []byte("line one\r\nline two\r\n"), 0o600))

			out, errOut, leaked, code := w.run("--title", "lane-a", "--program", w.script(standInAgent),
				"--prompt-file", promptFile, "--ready-timeout", "20", "--json")
			require.Equal(t, 0, code, "stderr: %s", errOut)

			// Item 4: standard output is the result and nothing else.
			assert.Empty(t, leaked, "nothing may reach the process's standard output")
			var res newSummary
			require.NoError(t, json.Unmarshal([]byte(out), &res), "stdout: %q", out)
			assert.Equal(t, "lane-a", res.Title)
			assert.Equal(t, "claudesquad_lane-a", res.Session)
			assert.Equal(t, 1, strings.Count(out, "\n"))
			assert.Empty(t, errOut)

			// Item 2: one message, both lines, no trailing empty one.
			assert.Equal(t, []string{"MSG[line one|line two]"}, w.messages())
			assert.Contains(t, w.sessions(), "claudesquad_lane-a")
		})
	}

	t.Run("plain output, no prompt", func(t *testing.T) {
		w := newWorld(t, "xterm-256color", true)
		out, errOut, leaked, code := w.run("--title", "lane-b", "--program", w.script(standInAgent))
		require.Equal(t, 0, code, errOut)
		assert.Empty(t, leaked)
		fields := strings.Split(strings.TrimSuffix(out, "\n"), "\t")
		require.Len(t, fields, 4, out)
		assert.Equal(t, "lane-b", fields[0])
		assert.Empty(t, w.messages())
	})

	t.Run("an existing title is refused", func(t *testing.T) {
		w := newWorld(t, "xterm-256color", true)
		prog := w.script(standInAgent)
		_, errOut, _, code := w.run("--title", "dup", "--program", prog)
		require.Equal(t, 0, code, errOut)
		_, errOut, _, code = w.run("--title", "dup", "--program", prog)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "already exists")
	})

	// Item 3: the program ends at once.
	t.Run("a program that exits is not reported as sendable", func(t *testing.T) {
		w := newWorld(t, "xterm-256color", true)
		_, errOut, _, code := w.run("--title", "short", "--program", "sleep 1", "--prompt", "hi", "--ready-timeout", "15")
		assert.Equal(t, 3, code, errOut)
		assert.Contains(t, errOut, "ended")
		assert.Contains(t, errOut, "will not work")
		assert.NotContains(t, w.sessions(), "claudesquad_short")
	})

	// Item 9: a dialog is not a ready prompt. Nothing is typed into it.
	t.Run("a trust dialog is not ready", func(t *testing.T) {
		w := newWorld(t, "xterm-256color", true)
		dialog := `#!/bin/bash
LOG=__LOG__
echo "Do you trust the files in this folder?"
echo "❯ 1. Yes, proceed"
while IFS= read -r line; do echo "MSG[$line]" >> "$LOG"; done
`
		_, errOut, _, code := w.run("--title", "dlg", "--program", w.script(dialog), "--agent-kind", "claude",
			"--prompt", "hi", "--ready-timeout", "4")
		assert.Equal(t, 2, code, errOut)
		assert.Contains(t, errOut, "nothing was sent")
		assert.Empty(t, w.messages())
	})

	// Item 11: the text went in but nothing on the screen changed.
	t.Run("a send that cannot be confirmed is exit 3", func(t *testing.T) {
		w := newWorld(t, "xterm-256color", true)
		deaf := `#!/bin/bash
stty -echo
echo "deaf agent ready"
sleep 60
`
		_, errOut, _, code := w.run("--title", "deaf", "--program", w.script(deaf), "--prompt", "hi", "--ready-timeout", "15")
		assert.Equal(t, 3, code, errOut)
		assert.Contains(t, errOut, "do not retry blindly")
	})

	t.Run("a blank prompt creates nothing", func(t *testing.T) {
		w := newWorld(t, "xterm-256color", true)
		_, errOut, _, code := w.run("--title", "blank", "--program", w.script(standInAgent), "--prompt", "  ")
		assert.Equal(t, 1, code, errOut)
		assert.NotContains(t, w.sessions(), "blank")
	})
}
