package tmux

import (
	"bytes"
	"sync"
	"time"
)

// backtickWindow is how soon a second backtick must follow the first to leave the agent. Two backticks are a detach
// key with no modifier, for remote-desktop clients (Jump Desktop) that lose Shift and Ctrl (Curtis, 2026-12-10).
const backtickWindow = 500 * time.Millisecond

// backtickMaxRead is the longest read whose last backtick is taken as a keypress. A longer read is a paste or a
// burst, and its backticks are forwarded as they are.
const backtickMaxRead = 8

// backtick is the key, 0x60.
const backtick = 0x60

var pasteStart = []byte("\x1b[200~")

// keyGate sits between the terminal and the agent. It forwards input, reports detach keys, and holds a lone
// backtick for up to window: a second backtick in that time detaches and neither reaches the agent; anything else,
// or the timer running out, forwards the held backtick first and then what came next, in order.
type keyGate struct {
	mu     sync.Mutex
	window time.Duration
	write  func([]byte)
	held   bool
	timer  *time.Timer
}

func newKeyGate(window time.Duration, write func([]byte)) *keyGate {
	return &keyGate{window: window, write: write}
}

// Feed takes one read from the terminal. It returns true when the read is a detach key; the caller then detaches
// and forwards nothing.
func (g *keyGate) Feed(in []byte) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held {
		g.held = false
		g.timer.Stop()
		if len(in) == 1 && in[0] == backtick {
			return true
		}
		g.write([]byte{backtick})
	}
	if string(in) == "\x60\x60" || IsDetachKey(in) {
		return true
	}
	if n := len(in); n > 0 && n <= backtickMaxRead && in[n-1] == backtick && !bytes.Contains(in, pasteStart) {
		if n > 1 {
			g.write(in[:n-1])
		}
		g.held = true
		g.timer = time.AfterFunc(g.window, g.flush)
		return false
	}
	g.write(in)
	return false
}

// flush forwards a held backtick whose window ran out.
func (g *keyGate) flush() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held {
		g.held = false
		g.write([]byte{backtick})
	}
}

// Stop drops a held backtick without forwarding it, for when the attach ends.
func (g *keyGate) Stop() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = false
	if g.timer != nil {
		g.timer.Stop()
	}
}
