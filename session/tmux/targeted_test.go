package tmux

import "testing"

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
