package session

import (
	"claude-squad/config"
	"claude-squad/log"
	"errors"
	"fmt"
	"time"
)

// External is what other writers have done to the stored list since this process
// last looked at it: an agent made by `claude-squad new`, removed or paused by another
// process, or moved by recover.
type External struct {
	// Added are stored entries this process does not hold.
	Added []InstanceData
	// Removed are instances this process holds that another writer has deleted (or
	// replaced by another instance of the same title).
	Removed []*Instance
	// Changed are the stored entries of held instances that another writer changed in
	// a way that matters: paused or resumed, finished creating, or moved. The held
	// instance is out of date and is to be replaced by one built from the entry.
	Changed []InstanceData
}

// Empty reports whether another writer has changed nothing.
func (e External) Empty() bool {
	return len(e.Added) == 0 && len(e.Removed) == 0 && len(e.Changed) == 0
}

// stampSettleTime is how old the state file must be before its stamp is trusted.
const stampSettleTime = 100 * time.Millisecond

// stamper is implemented by a state that can say cheaply whether its stored
// instances may have changed since it was last asked.
type stamper interface {
	InstancesStamp() (config.Stamp, error)
}

// Recheck makes the next External read the stored list whether or not it has changed,
// for a caller that left some of what External returned undone.
func (s *Storage) Recheck() {
	s.mu.Lock()
	s.hasStamp = false
	s.mu.Unlock()
}

// External compares the stored list with the instances the caller holds. It reads the
// state file only if its stamp has changed since the last call, so asking often costs
// one stat. It writes nothing: the caller's own saves change the file too, and come
// back as no difference at all.
//
// An instance is reported Removed only if this process has seen it stored (as loaded,
// or as it saved it): one that was never stored, such as the row a user is naming, is
// not another writer's to remove. An instance still being started by this process
// (Loading) is left alone entirely.
func (s *Storage) External(held []*Instance) (External, error) {
	var stamp config.Stamp
	stamped := false
	if st, ok := s.state.(stamper); ok {
		if v, err := st.InstancesStamp(); err == nil {
			stamp, stamped = v, true
			s.mu.Lock()
			same := s.hasStamp && s.stamp == v
			s.mu.Unlock()
			if same {
				return External{}, nil
			}
		}
	}

	var stored []InstanceData
	err := s.mutate(func(rows []InstanceData) ([]InstanceData, error) {
		stored = rows
		return nil, errNotWritten
	})
	if !errors.Is(err, errNotWritten) {
		return External{}, fmt.Errorf("could not read the stored instances: %w", err)
	}
	// The stamp is taken before the read, so a write that lands during it shows up as
	// another change at the next check.
	// A file modified moments ago is not trusted yet: the clock that dates files can be
	// coarse, so another write of the same size right after could carry the same
	// stamp. It is read again at the next check, which costs one more read.
	if stamped {
		settled := time.Since(time.Unix(0, stamp.ModNano)) > stampSettleTime
		s.mu.Lock()
		s.stamp, s.hasStamp = stamp, settled
		s.mu.Unlock()
	}

	var ext External
	heldBy := make(map[string]*Instance, len(held))
	for _, inst := range held {
		if inst.Title != "" {
			heldBy[inst.Title] = inst
		}
	}
	skipped := false
	storedTitles := make(map[string]bool, len(stored))
	for _, row := range stored {
		storedTitles[row.Title] = true
		inst, ok := heldBy[row.Title]
		if !ok {
			ext.Added = append(ext.Added, row)
			continue
		}
		// An instance this process is still creating is not started until the very end
		// of its start, and its reservation has been stored since the beginning: that row
		// is its own, not another writer's, and nothing of the instance is read while
		// another goroutine is starting it. The file is looked at again at the next
		// check, in case the row was another writer's after all (a name that clashes).
		if !inst.Started() || inst.Status == Loading {
			skipped = true
			continue
		}
		mine := inst.ToInstanceData()
		if !sameInstance(row, mine) {
			// The title was deleted and used again by another writer.
			ext.Removed = append(ext.Removed, inst)
			ext.Added = append(ext.Added, row)
			continue
		}
		// A change counts only if this process does not already show it: a creator that
		// has just stored the real state has not yet noted it as its base.
		if base := s.baseOf(mine); base != nil && changedElsewhere(*base, row) && changedElsewhere(mine, row) {
			ext.Changed = append(ext.Changed, row)
		}
	}
	if skipped {
		s.Recheck()
	}
	for _, inst := range held {
		if !inst.Started() || storedTitles[inst.Title] || inst.Status == Loading {
			continue
		}
		if s.baseOf(inst.ToInstanceData()) != nil {
			ext.Removed = append(ext.Removed, inst)
		}
	}
	return ext, nil
}

// changedElsewhere reports whether the stored entry differs from the one this process
// last knew in a way another writer decides: Running, Ready and the diff counts are
// what each process observes for itself, so they do not count.
func changedElsewhere(base, now InstanceData) bool {
	return (base.Status == Paused) != (now.Status == Paused) ||
		base.Creating != now.Creating ||
		base.Path != now.Path ||
		base.Branch != now.Branch ||
		base.Program != now.Program ||
		base.Worktree != now.Worktree
}

// Restore builds an instance for each entry, as LoadInstances does at launch (so its
// tmux session is attached to if it is running), and records the entries as stored.
// An entry that cannot be restored is skipped and its error returned.
func (s *Storage) Restore(rows []InstanceData) (instances []*Instance, errs []error) {
	for _, data := range rows {
		inst, err := FromInstanceData(data)
		if err != nil {
			log.WarningLog.Printf("could not restore instance %s: %v", data.Title, err)
			errs = append(errs, fmt.Errorf("failed to restore instance %s: %w", data.Title, err))
			continue
		}
		// As in LoadInstances: a session found gone is parked as paused; that is
		// observed here, not decided by anyone, so the base records it.
		data.Status = inst.Status
		s.setBase(data)
		instances = append(instances, inst)
	}
	return instances, errs
}
