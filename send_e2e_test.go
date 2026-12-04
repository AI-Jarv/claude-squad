package main

import (
	"bufio"
	"bytes"
	"claude-squad/session/tmux"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// This process has a provider-shaped input box. The test owns its terminal, home,
// repository and logs. Nothing reaches a provider, a production session or the network.
func TestTargetedFixtureProcess(t *testing.T) {
	kind := filepath.Base(os.Args[0])
	if (kind != "claude" && kind != "antigravity") || len(os.Args) < 2 {
		return
	}
	path := os.Args[len(os.Args)-1]
	setup := exec.Command("stty", "raw", "-echo")
	setup.Stdin = os.Stdin
	if err := setup.Run(); err != nil {
		os.Exit(5)
	}
	draw := func(value, footer string) {
		if kind == "antigravity" {
			fmt.Printf("\033[2J\033[H\033[?2004hAntigravity\r\n%s\r\n> %s", footer, value)
			return
		}
		if value == "" {
			value = "\x1b[2mTry a follow-up\x1b[22m"
		}
		fmt.Printf("\033[2J\033[H\033[?2004hClaude Code\r\n────────────────────\r\n❯ %s\r\n────────────────────\r\n%s\r\n", value, footer)
	}
	draw("", "? for shortcuts")
	var text strings.Builder
	inPaste := false
	input := bufio.NewReader(os.Stdin)
	for {
		c, err := input.ReadByte()
		if err != nil {
			os.Exit(0)
		}
		if c == 27 {
			marker := make([]byte, 5)
			if _, err := io.ReadFull(input, marker); err != nil {
				os.Exit(1)
			}
			if string(marker) == "[200~" {
				inPaste = true
			}
			if string(marker) == "[201~" {
				inPaste = false
				draw(text.String(), "? for shortcuts")
			}
			continue
		}
		if (c == '\r' || c == '\n') && !inPaste {
			if err := os.WriteFile(path, []byte(text.String()), 0600); err != nil {
				os.Exit(1)
			}
			text.Reset()
			draw("", "esc to interrupt")
			continue
		}
		text.WriteByte(c)
	}
}

func TestTargetedSendOnlyDeliversToRequestedLiveAgent(t *testing.T) {
	w := newWorld(t, "xterm-256color", true)
	binary := filepath.Join(filepath.Dir(w.home), "claude")
	exe, err := os.Executable()
	require.NoError(t, err)
	src, err := os.Open(exe)
	require.NoError(t, err)
	defer src.Close()
	dst, err := os.OpenFile(binary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	require.NoError(t, err)
	_, err = io.Copy(dst, src)
	require.NoError(t, err)
	require.NoError(t, dst.Close())
	// Antigravity supports bracketed paste, but its screen change alone is not an acknowledgement.
	agy := filepath.Join(filepath.Dir(w.home), "antigravity")
	require.NoError(t, os.Link(binary, agy))
	aglog := filepath.Join(w.home, "antigravity.log")
	_, msg, _, code := w.run("--title", "agi", "--program", agy+" -test.run=^TestTargetedFixtureProcess$ -- "+aglog, "--agent-kind", "antigravity")
	require.Equal(t, 0, code, msg)
	weak := newSendCmd()
	weak.SetArgs([]string{"--title", "agi", "--prompt", "first line\nsecond line", "--ready-timeout", "5"})
	require.Equal(t, exitSendIncomplete, exitCode(weak.Execute()))
	delivered, err := os.ReadFile(aglog)
	require.NoError(t, err)
	require.Equal(t, "first line\nsecond line", strings.ReplaceAll(string(delivered), "\r", "\n"))

	for _, title := range []string{"pilot", "pilot-other"} {
		program := binary + " -test.run=^TestTargetedFixtureProcess$ -- " + filepath.Join(w.home, title+".log")
		_, output, _, code := w.run("--title", title, "--program", program, "--agent-kind", "claude")
		require.Equal(t, 0, code, output)
	}
	cmd := newSendCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetArgs([]string{"--title", "pilot", "--prompt", "read inbox/ABC.md", "--ready-timeout", "5"})
	require.NoError(t, cmd.Execute())
	require.Equal(t, "submitted\n", output.String())
	result, err := os.ReadFile(filepath.Join(w.home, "pilot.log"))
	require.NoError(t, err)
	require.Equal(t, "read inbox/ABC.md", string(result))
	require.NoFileExists(t, filepath.Join(w.home, "pilot-other.log"))
	cmd = newSendCmd()
	cmd.SetArgs([]string{"--title", "pilot", "--prompt", "second", "--ready-timeout", "2"})
	require.Equal(t, exitNotReady, exitCode(cmd.Execute()))
	require.NoFileExists(t, filepath.Join(w.home, "pilot-other.log"))
	// A replacement with the same tmux title has no birth binding for this saved row.
	require.NoError(t, exec.Command("tmux", "kill-session", "-t", "="+tmux.SessionName("pilot")).Run())
	require.NoError(t, exec.Command("tmux", "new-session", "-d", "-s", tmux.SessionName("pilot"), "sleep 30").Run())
	cmd = newSendCmd()
	cmd.SetArgs([]string{"--title", "pilot", "--prompt", "never delivered", "--ready-timeout", "2"})
	require.Equal(t, exitNotReady, exitCode(cmd.Execute()))
	out, err := os.ReadFile(filepath.Join(w.home, "pilot.log"))
	require.NoError(t, err)
	require.Equal(t, string(result), string(out))
	require.NoFileExists(t, filepath.Join(w.home, "pilot-other.log"))
}
