package tmux

import "testing"

func TestTargetedClaudePlaceholder(t *testing.T) {
	s := NewTmuxSession("lane", "claude")
	for _, tc := range []struct {
		name, input string
		ready       bool
	}{
		{"dim suggestion", "\x1b[2mTry this\x1b[22m", true},
		{"multiline suggestion", "\x1b[2mTry\nthis\x1b[0m", true},
		{"draft", "my text", false},
		{"draft then hint", "my text\x1b[2mhint", false},
		{"hint and ordinary continuation", "\x1b[2mhint\x1b[22m\nmy text", false},
		{"rgb is not dim", "\x1b[38;2;2;22;2mdraft", false},
		{"palette is not dim", "\x1b[38;5;2mdraft", false},
		{"dim color", "\x1b[2;38;2;22;0;22mhint", true},
		{"indeterminate color", "\x1b[38;2;2mhint", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := s.sendReady(boxScreen(tc.input, "? for shortcuts")); got != tc.ready {
				t.Errorf("ready = %v, want %v", got, tc.ready)
			}
		})
	}
}

func TestTargetedSendNeedsEmptyIdleProviderInput(t *testing.T) {
	s := NewTmuxSession("lane", "antigravity")
	for _, tc := range []struct {
		screen string
		ready  bool
	}{
		{"Antigravity\n>", true}, {"Antigravity\n> draft", false}, {"Antigravity\nChoose an option (y/n)\n>", false},
		{"shell\n>", false}, {"Antigravity\nesc to interrupt\n>", false},
	} {
		if got := s.sendReady(tc.screen); got != tc.ready {
			t.Errorf("ready=%v, want %v, screen=%q", got, tc.ready, tc.screen)
		}
	}
	if KindOf("/usr/bin/antigravity", "") != ProgramAntigravity {
		t.Fatal("missing Antigravity kind")
	}
	if KindOf("pool-agent lane", "antigravity") != ProgramAntigravity {
		t.Fatal("missing launcher kind")
	}
}
