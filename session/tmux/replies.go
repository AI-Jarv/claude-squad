package tmux

import (
	"regexp"
	"time"
)

// Terminal replies on attach. When an agent is attached, the terminal answers tmux's queries: device attributes
// (CSI ? ... c, CSI > ... c), version (DCS >| ... ST) and colours (OSC 10/11 ... ST). Attach drops what it reads in its
// first 50ms, but the replies run past that, arrive split across reads, and the cut can fall inside one. What was left
// reached the agent as typed text (2026-12-10: ">|iTerm2 3.7.9" and "]10;rgb:dcaa/" in the agents' input) and could
// share a read with the user's next key.
//
//   - replyScanner follows escape-sequence state across the dropped reads, so the rest of a cut sequence is dropped.
//   - stringFilter drops DCS/OSC/APC/PM/SOS strings, across reads, that start within replyWindow of attaching.
//     A keyboard never sends one, but Alt-P or Alt-] with Option as Esc+ starts like one, hence the window and the cap.
//   - stripDA drops whole device-attribute replies in that window.

const replyWindow = 2 * time.Second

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

// stringFilter drops control strings across reads. A string is only entered when its introducer is seen whole
// (ESC and the next byte in the same read) and start is true; one already entered is followed to its end, or for
// at most stringCap bytes.
type stringFilter struct {
	state   int // scGround, scStr or scStrEsc
	dropped int
}

const stringCap = 4096

func (f *stringFilter) active() bool { return f.state != scGround }

func (f *stringFilter) filter(in []byte, start bool) []byte {
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		b := in[i]
		switch f.state {
		case scGround:
			if start && b == 0x1b && i+1 < len(in) {
				switch in[i+1] {
				case 'P', ']', '_', 'X', '^':
					f.state, f.dropped = scStr, 0
					i++
					continue
				}
			}
			out = append(out, b)
			continue
		case scStr:
			if b == 0x07 {
				f.state = scGround
			} else if b == 0x1b {
				f.state = scStrEsc
			}
		case scStrEsc:
			if b == '\\' {
				f.state = scGround
			} else {
				f.state = scStr
			}
		}
		if f.dropped++; f.dropped > stringCap {
			f.state = scGround
		}
	}
	return out
}

var deviceAttrs = regexp.MustCompile(`\x1b\[[?>][0-9;]*c`)

func stripDA(in []byte) []byte { return deviceAttrs.ReplaceAll(in, nil) }

// escSeqs lists the escape sequences in one read, for the log: sequences only, never the text around them.
var escSeq = regexp.MustCompile(`\x1b(?:\[[0-9;:?<=>]*[ -/]*[@-~]|O[0-9;]*[@-~]|[P\]_X^][^\x07\x1b]{0,40}(?:\x07|\x1b\\)?|.)`)

func escSeqs(in []byte) [][]byte { return escSeq.FindAll(in, -1) }
