package tmux

import "testing"

func TestCutReplyIsDropped(t *testing.T) {
	var s replyScanner
	s.feed([]byte("\x1b[?64;1;2;4;6;17;18;21;22;52c\x1b[>")) // what attach dropped on 2026-12-10
	if !s.mid() {
		t.Fatal("the drop ended inside a CSI reply")
	}
	rest := []byte("0;95;0c\x1b[1;2D")
	if got := string(rest[s.finish(rest):]); got != "\x1b[1;2D" {
		t.Fatalf("after the cut reply, %q remains", got)
	}
}

// The reads of 2026-12-10 02:39:38, as they arrived.
func TestSplitRepliesAreDropped(t *testing.T) {
	var f stringFilter
	reads := []string{
		"\x1bP>|iTerm2 3.7.9\x1b\\\x1b]10;rgb:dcaa/",
		"dcab/dcaa\x1b\\\x1b]11;rgb:158e/193a/1e",
		"\x1b\\",
		"\x1b]10;rgb:dcaa/dcab/dcaa\x1b\\\x1b]11;rg",
		"b:158e/193a/1e1e\x1b\\hello\x1b[1;2D",
	}
	got := ""
	for _, r := range reads {
		got += string(stripDA(f.filter([]byte(r), true)))
	}
	if got != "hello\x1b[1;2D" {
		t.Fatalf("got %q", got)
	}
}

func TestFilterLeavesKeysAlone(t *testing.T) {
	var f stringFilter
	for _, k := range []string{"\x1b", "\x1b[D", "\x1bOD", "hello", "\x1bP"} { // a bare ESC P at the end of a read is not entered
		if got := string(f.filter([]byte(k), false)); got != k {
			t.Errorf("outside the window %q became %q", k, got)
		}
	}
	var g stringFilter
	if got := string(g.filter([]byte("\x1b"), true)); got != "\x1b" {
		t.Errorf("a lone Escape was dropped: %q", got)
	}
}

func TestEscSeqsLogsNoText(t *testing.T) {
	got := escSeqs([]byte("secret\x1b[1;2Dmore\x1bO2Dx"))
	if len(got) != 2 || string(got[0]) != "\x1b[1;2D" || string(got[1]) != "\x1bO2D" {
		t.Fatalf("got %q", got)
	}
}
