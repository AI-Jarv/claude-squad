package tmux

import "testing"

func TestDetachKeys(t *testing.T) {
	for _, in := range []string{"\x11", "\x11\x11", "\x1b[113;5u", "\x1b[113;5:1u", "\x1b[27;5;113~", "\x1b[1;2D", "\x1b[1;2:1D", "\x1b[d",
		"\x1b[O\x1b[1;2D", "\x1b[1;2D\x1b[1;2:3D", "\x1b[1;2:1D\x1b[1;2:3D", "\x1b[I\x1b[1;2:1D", "\x1bO2D", "\x1bO1;2D"} {
		if !IsDetachKey([]byte(in)) {
			t.Errorf("%q should leave the agent", in)
		}
	}
	// Plain Left moves the agent's cursor, Escape interrupts it, releases and repeats are not presses, and typed or
	// pasted text must reach the agent.
	for _, in := range []string{"\x1b[D", "\x1bOD", "\x1b", "q", "hello", "\x1b[1;5D", "\x1b[1;3D", "\x1b[1;2:3D", "\x1b[1;2:2D", "paste\x11paste"} {
		if IsDetachKey([]byte(in)) {
			t.Errorf("%q must go to the agent", in)
		}
	}
}
