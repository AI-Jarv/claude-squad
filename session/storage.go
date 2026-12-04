package session

import (
	"claude-squad/config"
	"claude-squad/log"
	"claude-squad/session/tmux"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// InstanceData represents the serializable data of an Instance
type InstanceData struct {
	Title     string    `json:"title"`
	Path      string    `json:"path"`
	Branch    string    `json:"branch"`
	Status    Status    `json:"status"`
	Height    int       `json:"height"`
	Width     int       `json:"width"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	AutoYes   bool      `json:"auto_yes"`

	// Creating marks a reservation: the entry StartNewInstance stores before it
	// creates anything, and replaces with the real state when it has finished.
	Creating bool `json:"creating,omitempty"`
	// Held is an operator hold that preserves the worktree for an exact-title recovery.
	Held bool `json:"held,omitempty"`

	Program   string          `json:"program"`
	Worktree  GitWorktreeData `json:"worktree"`
	DiffStats DiffStatsData   `json:"diff_stats"`
}

// GitWorktreeData represents the serializable data of a GitWorktree
type GitWorktreeData struct {
	RepoPath         string `json:"repo_path"`
	WorktreePath     string `json:"worktree_path"`
	SessionName      string `json:"session_name"`
	BranchName       string `json:"branch_name"`
	BaseCommitSHA    string `json:"base_commit_sha"`
	IsExistingBranch bool   `json:"is_existing_branch"`
}

// DiffStatsData represents the serializable data of a DiffStats
type DiffStatsData struct {
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Content string `json:"content"`
}

// Errors returned by the list operations.
var (
	// ErrTitleExists means an instance with the same title, or a title that maps to
	// the same tmux session name, is already stored.
	ErrTitleExists = errors.New("an instance with that name already exists")
	// ErrInstanceLimit means the stored list is already at the limit.
	ErrInstanceLimit = errors.New("instance limit reached")
	// ErrInstanceReplaced means the stored entry with this title is a different
	// instance from the one the caller holds: the caller's was deleted and another
	// was created under the same title.
	ErrInstanceReplaced = errors.New("the stored instance with that name is a different instance")
	// ErrInstanceNotFound means no stored entry has the title.
	ErrInstanceNotFound = errors.New("instance not found")
	// ErrInstanceCreating means the stored entry is still a reservation: its creator
	// has not finished, or stopped part-way. Such an entry can be killed, not resumed.
	ErrInstanceCreating = errors.New("the instance is still being created (if its creator has stopped, kill it)")
	// ErrNotReservation means the entry is no longer a reservation: its creator has
	// finished, and it is an instance like any other.
	ErrNotReservation = errors.New("the instance has finished starting")
)

// sameInstance reports whether two entries describe the same instance. A title can
// be deleted and used again, so the title alone does not identify an instance; the
// title and the creation time together do.
func sameInstance(a, b InstanceData) bool {
	return a.Title == b.Title && a.CreatedAt.Equal(b.CreatedAt)
}

// mergeRow combines the caller's copy of an entry (mine) with the stored one
// (theirs), given the entry as this process last saw it stored (base). A field the
// caller has changed since base takes the caller's value; every other field keeps
// the stored value, so a caller that has changed nothing writes nothing, and cannot
// put back a paused state or worktree another writer has changed since. With no base
// the caller's copy is taken whole.
func mergeRow(base *InstanceData, mine, theirs InstanceData) InstanceData {
	if base == nil {
		return mine
	}
	out := theirs
	changed := false
	if mine.Path != base.Path {
		out.Path, changed = mine.Path, changed || mine.Path != theirs.Path
	}
	if mine.Branch != base.Branch {
		out.Branch, changed = mine.Branch, changed || mine.Branch != theirs.Branch
	}
	// Status: Running, Ready and Loading are what a process observes from moment to
	// moment, so differing from base in those does not mean the caller did anything.
	// What a writer decides is paused or not. If the caller paused or resumed since
	// base, its status is written. If it did not, the stored paused-or-not stands,
	// and the caller only refreshes the observed status of an entry that is running
	// on both sides.
	minePaused, basePaused, theirsPaused := mine.Status == Paused, base.Status == Paused, theirs.Status == Paused
	if (minePaused != basePaused || minePaused == theirsPaused) && mine.Status != theirs.Status {
		out.Status, changed = mine.Status, true
	}
	if mine.Height != base.Height {
		out.Height, changed = mine.Height, changed || mine.Height != theirs.Height
	}
	if mine.Width != base.Width {
		out.Width, changed = mine.Width, changed || mine.Width != theirs.Width
	}
	if mine.AutoYes != base.AutoYes {
		out.AutoYes, changed = mine.AutoYes, changed || mine.AutoYes != theirs.AutoYes
	}
	if mine.Creating != base.Creating {
		out.Creating, changed = mine.Creating, changed || mine.Creating != theirs.Creating
	}
	// Observations from an already open dashboard cannot lift an operator hold.
	if theirs.Held {
		out.Status = Paused
	}
	if mine.Program != base.Program {
		out.Program, changed = mine.Program, changed || mine.Program != theirs.Program
	}
	if mine.Worktree != base.Worktree {
		out.Worktree, changed = mine.Worktree, changed || mine.Worktree != theirs.Worktree
	}
	if mine.DiffStats != base.DiffStats {
		out.DiffStats, changed = mine.DiffStats, changed || mine.DiffStats != theirs.DiffStats
	}
	if changed {
		out.UpdatedAt = mine.UpdatedAt
	}
	return out
}

// Storage handles saving and loading instances using the state interface.
//
// Every write goes through mutate: under the state lock it re-reads the stored list
// from the state FILE, changes it, and writes it back. No write saves a list this
// process read earlier, so one process cannot erase what another wrote.
type Storage struct {
	state config.InstanceStorage

	// base holds, per title, the entry as this process last knew it: as it loaded
	// it, or as it last offered it for saving. It serves two purposes.
	//
	// A title in base has been seen stored. SyncInstances uses that to tell an
	// instance this process has just created (no base, so insert it) from one
	// another writer deleted (base, but no longer stored, so leave it deleted).
	//
	// The entry itself is what mergeRow compares the caller's copy against, to
	// find the fields this process has changed.
	mu   sync.Mutex
	base map[string]InstanceData
}

// NewStorage creates a new storage instance
func NewStorage(state config.InstanceStorage) (*Storage, error) {
	return &Storage{
		state: state,
		base:  make(map[string]InstanceData),
	}, nil
}

// mutate applies fn to the stored list as it is in the state file right now, under
// the state lock, and stores what fn returns. If fn returns an error nothing is
// written. fn must not call back into Storage, other than baseOf.
func (s *Storage) mutate(fn func(stored []InstanceData) ([]InstanceData, error)) error {
	return s.state.UpdateInstances(func(raw json.RawMessage) (json.RawMessage, error) {
		var stored []InstanceData
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &stored); err != nil {
				return nil, fmt.Errorf("failed to unmarshal stored instances: %w", err)
			}
		}
		updated, err := fn(stored)
		if err != nil {
			return nil, err
		}
		if updated == nil {
			updated = []InstanceData{}
		}
		jsonData, err := json.Marshal(updated)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal instances: %w", err)
		}
		return jsonData, nil
	})
}

func (s *Storage) setBase(rows ...InstanceData) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range rows {
		s.base[d.Title] = d
	}
}

// baseOf returns the caller's instance as this process last knew it stored, or nil
// if it has never seen that instance stored. A base for a different instance that
// had the same title does not count: that instance is gone, and this one is new.
func (s *Storage) baseOf(held InstanceData) *InstanceData {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.base[held.Title]; ok && sameInstance(d, held) {
		return &d
	}
	return nil
}

// SaveInstances replaces the stored list with exactly these instances. Anything
// another writer stored is discarded, so nothing in the application calls it; it
// remains for callers that really mean "this is the whole list".
func (s *Storage) SaveInstances(instances []*Instance) error {
	data := make([]InstanceData, 0)
	for _, instance := range instances {
		if instance.Started() {
			data = append(data, instance.ToInstanceData())
		}
	}
	if err := s.mutate(func([]InstanceData) ([]InstanceData, error) { return data, nil }); err != nil {
		return err
	}
	s.setBase(data...)
	return nil
}

// applyHeld merges the caller's entries into the stored list. For each held entry:
//
//   - stored, and the same instance: the fields the caller has changed are written
//     (see mergeRow);
//   - stored, but a different instance under the same title: left alone, and the
//     title is reported in replaced;
//   - not stored, and never seen stored by this process: it is new. If insert is
//     set it is appended, otherwise it is reported in gone;
//   - not stored, but seen stored before: another writer deleted it. It stays
//     deleted, and is reported in gone.
//
// Stored entries the caller does not hold are kept as they are, in their order.
func (s *Storage) applyHeld(stored, held []InstanceData, insert bool) (out []InstanceData, written []InstanceData, replaced, gone []string) {
	index := make(map[string]int, len(stored))
	for i, d := range stored {
		index[d.Title] = i
	}
	for _, d := range held {
		base := s.baseOf(d)
		if i, ok := index[d.Title]; ok {
			if !sameInstance(stored[i], d) {
				replaced = append(replaced, d.Title)
				continue
			}
			stored[i] = mergeRow(base, d, stored[i])
			written = append(written, d)
		} else if insert && base == nil {
			stored = append(stored, d)
			index[d.Title] = len(stored) - 1
			written = append(written, d)
		} else {
			gone = append(gone, d.Title)
		}
	}
	return stored, written, replaced, gone
}

// inCallerOrder puts the stored entries the caller holds into the caller's order,
// within the positions those entries already occupy. Entries the caller does not
// hold stay exactly where they are. This is how moving an instance up or down in
// one process is saved without disturbing entries another writer added.
func inCallerOrder(stored, held []InstanceData) []InstanceData {
	order := make([]string, 0, len(held))
	isHeld := make(map[string]bool, len(held))
	for _, d := range held {
		if !isHeld[d.Title] {
			isHeld[d.Title] = true
			order = append(order, d.Title)
		}
	}
	rows := make(map[string]InstanceData, len(order))
	var slots []int
	for i, d := range stored {
		if isHeld[d.Title] {
			rows[d.Title] = d
			slots = append(slots, i)
		}
	}
	next := 0
	for _, title := range order {
		if row, ok := rows[title]; ok {
			stored[slots[next]] = row
			next++
		}
	}
	return stored
}

// SyncInstances saves the caller's started instances without discarding what other
// writers did since this process read the list. See applyHeld for the rules: an
// instance deleted by another writer stays deleted, an instance replaced by another
// under the same title is not touched, and only the fields this process changed are
// written over a stored entry. The entries the caller holds are stored in the
// caller's order.
//
// Omitting an instance does NOT delete it -- use DeleteInstanceData.
//
// It works on InstanceData rather than *Instance because LoadInstances calls
// FromInstanceData, which restores a tmux session per entry. A save must not attach
// to anything.
func (s *Storage) SyncInstances(instances []*Instance) error {
	held := make([]InstanceData, 0, len(instances))
	for _, instance := range instances {
		if instance.Started() {
			held = append(held, instance.ToInstanceData())
		}
	}

	var written []InstanceData
	var replaced, gone []string
	err := s.mutate(func(stored []InstanceData) ([]InstanceData, error) {
		stored, written, replaced, gone = s.applyHeld(stored, held, true)
		return inCallerOrder(stored, written), nil
	})
	if err != nil {
		return err
	}
	s.setBase(written...)
	for _, title := range gone {
		log.WarningLog.Printf("instance %s was removed from the stored list by another writer; not saving it", title)
	}
	for _, title := range replaced {
		log.WarningLog.Printf("instance %s was replaced in the stored list by another instance of that name; not saving it", title)
	}
	return nil
}

// InsertInstanceData adds one entry to the stored list. It fails with ErrTitleExists
// if an entry has the same title or a title that maps to the same tmux session name,
// and with ErrInstanceLimit if the list already holds limit entries (limit <= 0 means
// no limit). The check and the insert happen under the state lock, so two inserters
// cannot both take the last slot or the same name.
func (s *Storage) InsertInstanceData(data InstanceData, limit int) error {
	name := tmux.SessionName(data.Title)
	err := s.mutate(func(stored []InstanceData) ([]InstanceData, error) {
		for _, d := range stored {
			if d.Title == data.Title || tmux.SessionName(d.Title) == name {
				return nil, fmt.Errorf("%w: %s", ErrTitleExists, d.Title)
			}
		}
		if limit > 0 && len(stored) >= limit {
			return nil, fmt.Errorf("%w (%d)", ErrInstanceLimit, limit)
		}
		return append(stored, data), nil
	})
	if err != nil {
		return err
	}
	s.setBase(data)
	return nil
}

// UpdateInstancesData writes the caller's changes to each updated entry over the
// stored entry for the same instance, and leaves every other stored entry exactly
// as it is, in its existing order. It never adds an entry. The titles of updated
// entries that are no longer stored are returned as gone: an entry deleted by
// another writer while the caller worked stays deleted, and the caller can undo
// what it did for it. The titles that now belong to a different instance are
// returned as replaced: that instance, and anything running under its name, is not
// the caller's.
func (s *Storage) UpdateInstancesData(updated []InstanceData) (gone, replaced []string, err error) {
	var written []InstanceData
	err = s.mutate(func(stored []InstanceData) ([]InstanceData, error) {
		stored, written, replaced, gone = s.applyHeld(stored, updated, false)
		return stored, nil
	})
	if err != nil {
		return nil, nil, err
	}
	s.setBase(written...)
	return gone, replaced, nil
}

// errNotWritten ends a mutate that only reads.
var errNotWritten = errors.New("nothing to write")

// Refresh brings up to date an instance this process loaded while another process
// was still creating it. What was loaded then is the reservation: paused, and with a
// worktree that says its branch is not the instance's to delete. Nothing else would
// ever correct that copy, since a save writes only what this process changed. Call it
// before acting on such an instance; for any other instance it does nothing.
//
// If the creator has finished, the instance takes the stored state (and attaches to
// its tmux session if it is running) and Refresh returns nil. It returns
// ErrInstanceCreating if the entry is still a reservation, ErrInstanceReplaced if
// the title now belongs to a different instance, and an error if it is gone.
func (s *Storage) Refresh(instance *Instance) error {
	if !instance.creating {
		return nil
	}
	held := instance.ToInstanceData()
	row, err := s.storedRow(held)
	if err != nil {
		return err
	}
	if row.Creating {
		return fmt.Errorf("%w: %s", ErrInstanceCreating, held.Title)
	}
	if err := instance.adopt(*row); err != nil {
		return err
	}
	row.Status = instance.Status
	s.setBase(*row)
	return nil
}

// storedRow reads the stored entry for the instance the caller holds. It returns
// ErrInstanceNotFound if no entry has the title, and ErrInstanceReplaced if the
// title now belongs to a different instance. It writes nothing.
func (s *Storage) storedRow(held InstanceData) (*InstanceData, error) {
	var row *InstanceData
	err := s.mutate(func(stored []InstanceData) ([]InstanceData, error) {
		for i := range stored {
			if stored[i].Title == held.Title {
				row = &stored[i]
			}
		}
		return nil, errNotWritten
	})
	switch {
	case !errors.Is(err, errNotWritten):
		return nil, err
	case row == nil:
		return nil, fmt.Errorf("%w: %s", ErrInstanceNotFound, held.Title)
	case !sameInstance(*row, held):
		return nil, fmt.Errorf("%w: %s", ErrInstanceReplaced, held.Title)
	}
	return row, nil
}

// CheckHeld reports whether the stored entry of that title is still the instance
// the caller holds: ErrInstanceNotFound or ErrInstanceReplaced if another writer
// has deleted it, or deleted it and made another of that name. The tmux session
// name follows from the title, so after that a session of the name is not this
// instance's, and the caller must not kill, attach to or start one for it.
func (s *Storage) CheckHeld(instance *Instance) error {
	row, err := s.storedRow(instance.ToInstanceData())
	if err == nil && row.Held {
		return errors.New("this worktree is on hold; resume it with recover --title")
	}
	return err
}

// ChangeDashboardState serializes pause and resume with targeted send, hold and
// recovery. An open dashboard cannot remove or restart a newly held worktree.
func (s *Storage) ChangeDashboardState(instance *Instance, change func() error) error {
	unlock, err := config.LockDelivery(tmux.SessionName(instance.Title))
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.CheckHeld(instance); err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	return s.UpdateInstance(instance)
}

// LoadInstancesRaw loads instance data without starting them.
// This is useful for inspecting instances before attempting to restore tmux sessions.
func (s *Storage) LoadInstancesRaw() ([]InstanceData, error) {
	jsonData := s.state.GetInstances()

	var instancesData []InstanceData
	if err := json.Unmarshal(jsonData, &instancesData); err != nil {
		return nil, fmt.Errorf("failed to unmarshal instances: %w", err)
	}
	s.setBase(instancesData...)

	return instancesData, nil
}

// LoadInstances loads the list of instances from disk
func (s *Storage) LoadInstances() ([]*Instance, error) {
	jsonData := s.state.GetInstances()

	var instancesData []InstanceData
	if err := json.Unmarshal(jsonData, &instancesData); err != nil {
		return nil, fmt.Errorf("failed to unmarshal instances: %w", err)
	}

	instances := make([]*Instance, len(instancesData))
	for i, data := range instancesData {
		instance, err := FromInstanceData(data)
		if err != nil {
			return nil, fmt.Errorf("failed to create instance %s: %w", data.Title, err)
		}
		instances[i] = instance
		// FromInstanceData parks an instance as paused when its tmux session is
		// gone. That is something this process observed, not a pause it decided, so
		// it goes into the base: only a pause or resume made after loading counts
		// as this process's change.
		instancesData[i].Status = instance.Status
	}
	s.setBase(instancesData...)

	return instances, nil
}

// DeleteInstance removes the entry with this title from the stored list, whichever
// instance it is, leaving every other entry as it is. It does not load or attach to
// any instance. A caller that holds an instance should use DeleteInstanceData, which
// will not delete a different instance that has taken the title.
func (s *Storage) DeleteInstance(title string) error {
	return s.deleteWhere(title, nil, false)
}

// DeleteInstanceData removes the stored entry for the instance the caller holds. If
// the title is stored but now belongs to a different instance, nothing is deleted
// and ErrInstanceReplaced is returned.
func (s *Storage) DeleteInstanceData(held InstanceData) error {
	return s.deleteWhere(held.Title, &held, false)
}

// DeleteReservation removes the stored entry for the instance the caller holds, if
// it is still a reservation. It is how a process that did not create the instance
// cancels it: the entry goes, and nothing else is touched. If the creator finished
// first, nothing is deleted and ErrNotReservation is returned, so a finished
// instance is never dropped from the list with its session left running.
func (s *Storage) DeleteReservation(held InstanceData) error {
	return s.deleteWhere(held.Title, &held, true)
}

func (s *Storage) deleteWhere(title string, held *InstanceData, reservationOnly bool) error {
	err := s.mutate(func(stored []InstanceData) ([]InstanceData, error) {
		kept := make([]InstanceData, 0, len(stored))
		for _, d := range stored {
			if d.Title != title {
				kept = append(kept, d)
			} else if held != nil && !sameInstance(d, *held) {
				return nil, fmt.Errorf("%w: %s", ErrInstanceReplaced, title)
			} else if reservationOnly && !d.Creating {
				return nil, fmt.Errorf("%w: %s", ErrNotReservation, title)
			}
		}
		if len(kept) == len(stored) {
			return nil, fmt.Errorf("%w: %s", ErrInstanceNotFound, title)
		}
		return kept, nil
	})
	if err != nil {
		return err
	}
	// The base is kept, not forgotten: it marks the instance as one that was stored
	// and is now deleted. If the caller still holds it when it next saves, it is
	// "gone" and stays deleted, never taken for a new instance and inserted again.
	// A different instance created later under the title has no base and is new.
	return nil
}

// UpdateInstance updates an existing instance in storage
func (s *Storage) UpdateInstance(instance *Instance) error {
	data := instance.ToInstanceData()
	gone, replaced, err := s.UpdateInstancesData([]InstanceData{data})
	if err != nil {
		return err
	}
	if len(replaced) > 0 {
		return fmt.Errorf("%w: %s", ErrInstanceReplaced, data.Title)
	}
	if len(gone) > 0 {
		return fmt.Errorf("%w: %s", ErrInstanceNotFound, data.Title)
	}
	return nil
}

// DeleteAllInstances removes all stored instances
func (s *Storage) DeleteAllInstances() error {
	s.mu.Lock()
	s.base = make(map[string]InstanceData)
	s.mu.Unlock()
	return s.state.DeleteAllInstances()
}
