package tmux

import "regexp"

// Terminal replies on attach. When an agent is attached, the terminal answers tmux's queries (device attributes,
// version, colours). Attach drops everything read in its first 50ms, and that cut can fall inside a reply: the rest of
// it then reached the agent as typed text (seen 2026-12-10: ">|iTerm2 3.7.9" in Codex's input box) and could share a
// read with the user's next key. replyScanner follows the escape-sequence state across the dropped reads so the rest
// of a cut reply is dropped too, and stripReplies removes whole replies that arrive in the first second.

const (
	scGround = iota
	scEsc
	scCSI
	scStr    // DCS, OSC, APC, SOS or PM string
	scStrEsc // ESC inside a string: '\' ends it
)

type replyScanner struct{ state int }

func (s *replyScanner) step(b byte) {
	switch s.state {
	case scGround:
		if b == 0x1b {
			s.state = scEsc
		}
	case scEsc:
		switch b {
		case '[':
			s.state = scCSI
		case 'P', ']', '_', 'X', '^':
			s.state = scStr
		default:
			s.state = scGround
		}
	case scCSI:
		if b >= 0x40 && b <= 0x7e {
			s.state = scGround
		}
	case scStr:
		if b == 0x07 {
			s.state = scGround
		} else if b == 0x1b {
			s.state = scStrEsc
		}
	case scStrEsc:
		if b == '\\' {
			s.state = scGround
		} else {
			s.state = scStr
		}
	}
}

// feed runs dropped bytes through the scanner.
func (s *replyScanner) feed(in []byte) {
	for _, b := range in {
		s.step(b)
	}
}

// mid reports whether the dropped bytes ended inside an escape sequence.
func (s *replyScanner) mid() bool { return s.state != scGround }

// finish consumes the rest of a cut sequence from in and returns how many bytes belong to it.
func (s *replyScanner) finish(in []byte) int {
	for i, b := range in {
		s.step(b)
		if s.state == scGround {
			return i + 1
		}
	}
	return len(in)
}

// terminalReply matches whole replies to device-attribute (DA1, DA2), version (XTVERSION) and colour (OSC 10-19) queries.
var terminalReply = regexp.MustCompile(`\x1b\[[?>][0-9;]*c|\x1bP[>!]\|[^\x1b]*\x1b\\|\x1b\]1[0-9];[^\x07\x1b]*(?:\x07|\x1b\\)`)

func stripReplies(in []byte) []byte { return terminalReply.ReplaceAll(in, nil) }

// escSeqs lists the escape sequences in one read, for the log: sequences only, never the text around them.
var escSeq = regexp.MustCompile(`\x1b(?:\[[0-9;:?<=>]*[ -/]*[@-~]|[P\]_X^][^\x07\x1b]{0,40}(?:\x07|\x1b\\)?|.)`)

func escSeqs(in []byte) [][]byte { return escSeq.FindAll(in, -1) }
