package tmux

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const testWindow = 60 * time.Millisecond

type sink struct {
	mu  sync.Mutex
	out []byte
}

func (s *sink) write(b []byte) { s.mu.Lock(); s.out = append(s.out, b...); s.mu.Unlock() }
func (s *sink) got() string    { s.mu.Lock(); defer s.mu.Unlock(); return string(s.out) }

func newTestGate() (*keyGate, *sink) {
	s := &sink{}
	return newKeyGate(testWindow, s.write), s
}

func TestSingleBacktickIsForwardedAfterTheWindow(t *testing.T) {
	g, s := newTestGate()
	require.False(t, g.Feed([]byte("`")))
	require.Equal(t, "", s.got(), "held while a second one may come")
	time.Sleep(3 * testWindow)
	require.Equal(t, "`", s.got())
}

func TestDoubleBacktickDetaches(t *testing.T) {
	g, s := newTestGate()
	require.False(t, g.Feed([]byte("`")))
	require.True(t, g.Feed([]byte("`")))
	time.Sleep(3 * testWindow)
	require.Equal(t, "", s.got(), "neither backtick reaches the agent")
}

func TestDoubleBacktickInOneReadDetaches(t *testing.T) {
	g, s := newTestGate()
	require.True(t, g.Feed([]byte("``")))
	require.Equal(t, "", s.got())
}

func TestBacktickThenLetterForwardsBothInOrder(t *testing.T) {
	g, s := newTestGate()
	require.False(t, g.Feed([]byte("`")))
	require.False(t, g.Feed([]byte("x")))
	require.Equal(t, "`x", s.got())
	time.Sleep(3 * testWindow)
	require.Equal(t, "`x", s.got(), "the backtick is not sent twice")
}

func TestBackticksTooFarApartDoNotDetach(t *testing.T) {
	g, s := newTestGate()
	require.False(t, g.Feed([]byte("`")))
	time.Sleep(3 * testWindow)
	require.False(t, g.Feed([]byte("`")))
	time.Sleep(3 * testWindow)
	require.Equal(t, "``", s.got())
}

func TestShortReadEndingInBacktickHoldsOnlyTheBacktick(t *testing.T) {
	g, s := newTestGate()
	require.False(t, g.Feed([]byte("ab`")))
	require.Equal(t, "ab", s.got())
	require.True(t, g.Feed([]byte("`")))
	require.Equal(t, "ab", s.got())
}

func TestPasteWithBackticksDoesNotDetach(t *testing.T) {
	for _, paste := range []string{
		"\x1b[200~run ``make`` now\x1b[201~",
		"\x1b[200~``\x1b[201~",
		"some text with `` inside it",
		"a longer burst ending in `",
	} {
		g, s := newTestGate()
		require.False(t, g.Feed([]byte(paste)), "%q", paste)
		require.Equal(t, paste, s.got(), "%q is forwarded whole", paste)
		require.False(t, g.Feed([]byte("`")), "a backtick after a paste is held, not a detach")
		g.Stop()
	}
}

func TestOtherDetachKeysStillWork(t *testing.T) {
	for _, k := range []string{"\x11", "\x1b[1;2D", "\x1bO2D", "\x1b[113;5u"} {
		g, s := newTestGate()
		require.True(t, g.Feed([]byte(k)), "%q", k)
		require.Equal(t, "", s.got())
	}
	g, s := newTestGate()
	require.False(t, g.Feed([]byte("`")))
	require.True(t, g.Feed([]byte("\x1b[1;2D")), "Shift-Left after a backtick still detaches")
	require.Equal(t, "`", s.got(), "the held backtick went first")
}

func TestStopDropsAHeldBacktick(t *testing.T) {
	g, s := newTestGate()
	require.False(t, g.Feed([]byte("`")))
	g.Stop()
	time.Sleep(3 * testWindow)
	require.Equal(t, "", s.got())
}
