package tmux

import "testing"

func TestCutReplyIsDropped(t *testing.T) {
	var s replyScanner
	s.feed([]byte("\x1b[?64;1;2;4;6;17;18;21;22;52c\x1b[>")) // what attach dropped on 2026-12-10
	if !s.mid() {
		t.Fatal("the drop ended inside a CSI reply")
	}
	rest := []byte("0;95;0c\x1b[1;2D")
	n := s.finish(rest)
	if got := string(rest[n:]); got != "\x1b[1;2D" {
		t.Fatalf("after the cut reply, %q should remain", got)
	}
	var d replyScanner
	d.feed([]byte("\x1bP>|iTer"))
	r2 := []byte("m2 3.7.9\x1b\\x")
	if got := string(r2[d.finish(r2):]); got != "x" {
		t.Fatalf("cut DCS: %q left", got)
	}
}

func TestStripReplies(t *testing.T) {
	in := "\x1bP>|iTerm2 3.7.9\x1b\\\x1b[>0;95;0c\x1b]11;rgb:0000/0000/0000\x07\x1b[1;2D"
	if got := string(stripReplies([]byte(in))); got != "\x1b[1;2D" {
		t.Fatalf("got %q", got)
	}
	if got := string(stripReplies([]byte("hello \x1b[D"))); got != "hello \x1b[D" {
		t.Fatalf("typed input changed: %q", got)
	}
}

func TestEscSeqsLogsNoText(t *testing.T) {
	got := escSeqs([]byte("secret\x1b[1;2Dmore"))
	if len(got) != 1 || string(got[0]) != "\x1b[1;2D" {
		t.Fatalf("got %q", got)
	}
}
