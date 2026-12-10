package tmux

import "testing"

func TestDetachKeys(t *testing.T) {
	for _, in := range []string{"\x11", "\x1b[113;5u", "\x1b[113;5:1u", "\x1b[27;5;113~", "\x1b[1;2D", "\x1b[1;2:1D", "\x1b[d"} {
		if !IsDetachKey([]byte(in)) {
			t.Errorf("%q should leave the agent", in)
		}
	}
	// Plain Left moves Claude Code's cursor, Escape interrupts it, and typed text must reach the agent.
	for _, in := range []string{"\x1b[D", "\x1bOD", "\x1b", "q", "\x11\x11", "hello", "\x1b[1;5D", "\x1b[1;3D"} {
		if IsDetachKey([]byte(in)) {
			t.Errorf("%q must go to the agent", in)
		}
	}
}
