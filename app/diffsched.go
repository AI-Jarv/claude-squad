package app

import (
	"sort"
	"sync"
	"time"

	"claude-squad/session"
)

// How often the dashboard asks git about each agent's worktree.
//
// The screen of every agent is still polled every tick (that is what keeps busy, idle and
// waiting live). Git is the expensive part: the selected agent's diff is refreshed every
// tick because the diff pane shows it, and every other agent's +/- counts are refreshed in
// turns.
const (
	// diffRefreshInterval is the longest an unselected agent's counts go without a refresh.
	diffRefreshInterval = 30 * time.Second
	// diffChangedMinGap is the shortest gap between two refreshes of an unselected agent,
	// even when its screen keeps changing. A working agent's screen changes every tick.
	diffChangedMinGap = 5 * time.Second
	// diffMaxPerTick bounds the unselected agents counted in one tick, so refreshes that
	// fall due together are spread over the following ticks, oldest first.
	diffMaxPerTick = 4
	// diffMaxConcurrent is the ceiling on git diff runs at once. A tick never starts more
	// than this many together, however many agents there are.
	diffMaxConcurrent = 4
)

type diffAction int

const (
	diffSkip    diffAction = iota // keep the last counts
	diffNumstat                   // +/- counts only
	diffFull                      // full diff for the diff pane
)

// diffScheduler decides, tick by tick, which agents get a git diff. The zero value works.
type diffScheduler struct {
	mu      sync.Mutex
	last    map[*session.Instance]time.Time // when each agent's counts were last refreshed
	changed map[*session.Instance]bool      // its screen changed since then
	seen    int
}

// plan returns the action for every active agent on the tick at now. updated says which
// agents' screens changed since the previous poll. It also records the refreshes it orders.
func (s *diffScheduler) plan(now time.Time, active []*session.Instance, selected *session.Instance, updated map[*session.Instance]bool) map[*session.Instance]diffAction {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		s.last = map[*session.Instance]time.Time{}
		s.changed = map[*session.Instance]bool{}
	}

	live := make(map[*session.Instance]bool, len(active))
	for _, inst := range active {
		live[inst] = true
		if _, ok := s.last[inst]; !ok {
			// First sight: its refresh falls due somewhere in the next 30 s, one second
			// apart from the agent seen before it, so a dashboard that opens with 100
			// agents does not count all of them in the same tick.
			offset := time.Duration(s.seen%int(diffRefreshInterval/time.Second)) * time.Second
			s.seen++
			s.last[inst] = now.Add(offset - diffRefreshInterval)
		}
		if updated[inst] {
			s.changed[inst] = true
		}
	}
	for inst := range s.last {
		if !live[inst] {
			delete(s.last, inst)
			delete(s.changed, inst)
		}
	}

	actions := make(map[*session.Instance]diffAction, len(active))
	var due []*session.Instance
	for _, inst := range active {
		since := now.Sub(s.last[inst])
		switch {
		case inst == selected:
			actions[inst] = diffFull
		case since >= diffRefreshInterval, s.changed[inst] && since >= diffChangedMinGap:
			due = append(due, inst)
		}
	}
	sort.SliceStable(due, func(i, j int) bool { return s.last[due[i]].Before(s.last[due[j]]) })
	if len(due) > diffMaxPerTick {
		due = due[:diffMaxPerTick]
	}
	for _, inst := range due {
		actions[inst] = diffNumstat
	}
	for inst := range actions {
		s.last[inst] = now
		s.changed[inst] = false
	}
	return actions
}
