package app

import (
	"testing"
	"time"

	"claude-squad/session"

	"github.com/stretchr/testify/assert"
)

func agents(n int) []*session.Instance {
	out := make([]*session.Instance, n)
	for i := range out {
		out[i] = &session.Instance{}
	}
	return out
}

func count(m map[*session.Instance]diffAction, a diffAction) int {
	n := 0
	for _, v := range m {
		if v == a {
			n++
		}
	}
	return n
}

var t0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func TestSelectedAgentGetsAFullDiffEveryTick(t *testing.T) {
	var s diffScheduler
	a := agents(3)
	for i := 0; i < 10; i++ {
		got := s.plan(t0.Add(time.Duration(i)*500*time.Millisecond), a, a[1], nil)
		assert.Equal(t, diffFull, got[a[1]], "tick %d", i)
	}
}

func TestSelectionChangeGivesTheNewAgentAFullDiffAtOnce(t *testing.T) {
	var s diffScheduler
	a := agents(3)
	s.plan(t0, a, a[0], nil)
	got := s.plan(t0.Add(500*time.Millisecond), a, a[2], nil)
	assert.Equal(t, diffFull, got[a[2]])
	assert.NotEqual(t, diffFull, got[a[0]], "the old selection is no longer given a full diff")
}

func TestUnselectedAgentsAreCountedAtMostEveryThirtySeconds(t *testing.T) {
	var s diffScheduler
	a := agents(5)
	counts := map[*session.Instance]int{}
	// 5 minutes of ticks, screens never change
	for i := 0; i < 600; i++ {
		for inst, act := range s.plan(t0.Add(time.Duration(i)*500*time.Millisecond), a, a[0], nil) {
			if act == diffNumstat {
				counts[inst]++
			}
		}
	}
	for _, inst := range a[1:] {
		// every 30 s over 300 s is 10 refreshes, plus at most one from the first spread
		assert.GreaterOrEqual(t, counts[inst], 9)
		assert.LessOrEqual(t, counts[inst], 11)
	}
}

func TestFirstRefreshesAreSpreadNotBunched(t *testing.T) {
	var s diffScheduler
	a := agents(100)
	perTick := 0
	maxPerTick := 0
	for i := 0; i < 120; i++ { // 60 s
		got := s.plan(t0.Add(time.Duration(i)*500*time.Millisecond), a, a[0], nil)
		perTick = count(got, diffNumstat)
		if perTick > maxPerTick {
			maxPerTick = perTick
		}
	}
	assert.LessOrEqual(t, maxPerTick, diffMaxPerTick)
}

func TestNoTickCountsMoreThanTheCeiling(t *testing.T) {
	var s diffScheduler
	a := agents(100)
	// every screen changes every tick, the worst case
	changed := map[*session.Instance]bool{}
	for _, inst := range a {
		changed[inst] = true
	}
	for i := 0; i < 200; i++ {
		got := s.plan(t0.Add(time.Duration(i)*500*time.Millisecond), a, a[0], changed)
		assert.LessOrEqual(t, count(got, diffNumstat), diffMaxPerTick)
		assert.Equal(t, 1, count(got, diffFull))
	}
}

func TestChangedScreenIsCountedSoonerButNotEveryTick(t *testing.T) {
	var s diffScheduler
	a := agents(2)
	s.plan(t0, a, a[0], nil)
	// a[1] was counted at base
	base := t0.Add(time.Minute)
	s.mu.Lock()
	s.last[a[1]] = base
	s.mu.Unlock()

	// its screen changes 0.5 s later: too soon after the count
	got := s.plan(base.Add(500*time.Millisecond), a, a[0], map[*session.Instance]bool{a[1]: true})
	assert.Equal(t, diffSkip, got[a[1]], "changed 0.5 s after a count waits")

	// the change is remembered; once the minimum gap has passed it is counted, well before 30 s
	got = s.plan(base.Add(diffChangedMinGap), a, a[0], nil)
	assert.Equal(t, diffNumstat, got[a[1]])

	// and not again without another change
	got = s.plan(base.Add(diffChangedMinGap+10*time.Second), a, a[0], nil)
	assert.Equal(t, diffSkip, got[a[1]])
}

func TestUnchangedScreenIsNotCountedBeforeThirtySeconds(t *testing.T) {
	var s diffScheduler
	a := agents(2)
	for i := 0; i < 80; i++ {
		s.plan(t0.Add(time.Duration(i)*500*time.Millisecond), a, a[0], nil)
	}
	base := t0.Add(40 * time.Second)
	s.plan(base, a, a[0], nil) // whichever was due is now counted
	// force a known count time for a[1]
	s.mu.Lock()
	s.last[a[1]] = base
	s.mu.Unlock()
	for d := 500 * time.Millisecond; d < diffRefreshInterval; d += 500 * time.Millisecond {
		got := s.plan(base.Add(d), a, a[0], nil)
		assert.Equal(t, diffSkip, got[a[1]], "at +%v", d)
	}
	got := s.plan(base.Add(diffRefreshInterval), a, a[0], nil)
	assert.Equal(t, diffNumstat, got[a[1]])
}

func TestAgentsThatGoAwayAreForgotten(t *testing.T) {
	var s diffScheduler
	a := agents(3)
	s.plan(t0, a, a[0], nil)
	s.plan(t0.Add(time.Second), a[:1], a[0], nil)
	assert.Len(t, s.last, 1)
	assert.Len(t, s.changed, 1)
}

func TestNoSelectionStillSchedulesCounts(t *testing.T) {
	var s diffScheduler
	a := agents(3)
	got := s.plan(t0, a, nil, nil)
	assert.Equal(t, 0, count(got, diffFull))
}
