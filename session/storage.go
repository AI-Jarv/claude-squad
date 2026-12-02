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

// Errors returned by InsertInstanceData.
var (
	// ErrTitleExists means an instance with the same title, or a title that maps to
	// the same tmux session name, is already stored.
	ErrTitleExists = errors.New("an instance with that name already exists")
	// ErrInstanceLimit means the stored list is already at the limit.
	ErrInstanceLimit = errors.New("instance limit reached")
)

// Storage handles saving and loading instances using the state interface.
//
// Every write goes through mutate: under the state lock it re-reads the stored list
// from the state FILE, changes it, and writes it back. No write saves a list this
// process read earlier, so one process cannot erase what another wrote.
type Storage struct {
	state config.InstanceStorage

	// known holds the titles this process has seen in the stored list (loaded, or
	// written by it). SyncInstances uses it to tell an instance it has just created
	// (not known, so insert it) from one another writer deleted (known but no longer
	// stored, so leave it deleted).
	mu    sync.Mutex
	known map[string]struct{}
}

// NewStorage creates a new storage instance
func NewStorage(state config.InstanceStorage) (*Storage, error) {
	return &Storage{
		state: state,
		known: make(map[string]struct{}),
	}, nil
}

// mutate applies fn to the stored list as it is in the state file right now, under
// the state lock, and stores what fn returns. If fn returns an error nothing is
// written. fn must not call back into Storage.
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

func (s *Storage) markKnown(titles ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range titles {
		s.known[t] = struct{}{}
	}
}

func (s *Storage) forget(title string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.known, title)
}

func (s *Storage) isKnown(title string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.known[title]
	return ok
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
	for _, d := range data {
		s.markKnown(d.Title)
	}
	return nil
}

// SyncInstances saves the caller's started instances without discarding what other
// writers did since this process read the list:
//
//   - an instance that is stored is updated with the caller's copy;
//   - an instance this process has not seen stored before is new, and is inserted;
//   - an instance this process has seen stored, but which is no longer stored, was
//     deleted by another writer. It stays deleted;
//   - stored instances the caller does not hold are kept as they are.
//
// Omitting an instance therefore does NOT delete it -- use DeleteInstance.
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

	var written, dropped []string
	err := s.mutate(func(stored []InstanceData) ([]InstanceData, error) {
		written, dropped = nil, nil
		index := make(map[string]int, len(stored))
		for i, d := range stored {
			index[d.Title] = i
		}
		for _, d := range held {
			if i, ok := index[d.Title]; ok {
				stored[i] = d
				written = append(written, d.Title)
			} else if !s.isKnown(d.Title) {
				stored = append(stored, d)
				written = append(written, d.Title)
			} else {
				dropped = append(dropped, d.Title)
			}
		}
		return stored, nil
	})
	if err != nil {
		return err
	}
	s.markKnown(written...)
	for _, title := range dropped {
		log.WarningLog.Printf("instance %s was removed from the stored list by another writer; not saving it", title)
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
	s.markKnown(data.Title)
	return nil
}

// UpdateInstancesData writes each updated entry over the stored entry of the same
// title and leaves every other stored entry exactly as it is, in its existing
// order. It never adds an entry: the titles of updated entries that are no longer
// stored are returned as missing, so the caller can undo what it did for them. An
// entry deleted by another writer while the caller worked stays deleted.
func (s *Storage) UpdateInstancesData(updated []InstanceData) (missing []string, err error) {
	var found []string
	err = s.mutate(func(stored []InstanceData) ([]InstanceData, error) {
		found, missing = nil, nil
		index := make(map[string]int, len(stored))
		for i, d := range stored {
			index[d.Title] = i
		}
		for _, d := range updated {
			if i, ok := index[d.Title]; ok {
				stored[i] = d
				found = append(found, d.Title)
			} else {
				missing = append(missing, d.Title)
			}
		}
		return stored, nil
	})
	if err != nil {
		return nil, err
	}
	s.markKnown(found...)
	return missing, nil
}

// LoadInstancesRaw loads instance data without starting them.
// This is useful for inspecting instances before attempting to restore tmux sessions.
func (s *Storage) LoadInstancesRaw() ([]InstanceData, error) {
	jsonData := s.state.GetInstances()

	var instancesData []InstanceData
	if err := json.Unmarshal(jsonData, &instancesData); err != nil {
		return nil, fmt.Errorf("failed to unmarshal instances: %w", err)
	}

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
	}
	for _, data := range instancesData {
		s.markKnown(data.Title)
	}

	return instances, nil
}

// DeleteInstance removes the entry with this title from the stored list, leaving
// every other entry as it is. It does not load or attach to any instance.
func (s *Storage) DeleteInstance(title string) error {
	err := s.mutate(func(stored []InstanceData) ([]InstanceData, error) {
		kept := make([]InstanceData, 0, len(stored))
		for _, d := range stored {
			if d.Title != title {
				kept = append(kept, d)
			}
		}
		if len(kept) == len(stored) {
			return nil, fmt.Errorf("instance not found: %s", title)
		}
		return kept, nil
	})
	if err != nil {
		return err
	}
	s.forget(title)
	return nil
}

// UpdateInstance updates an existing instance in storage
func (s *Storage) UpdateInstance(instance *Instance) error {
	data := instance.ToInstanceData()
	missing, err := s.UpdateInstancesData([]InstanceData{data})
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("instance not found: %s", data.Title)
	}
	return nil
}

// DeleteAllInstances removes all stored instances
func (s *Storage) DeleteAllInstances() error {
	s.mu.Lock()
	s.known = make(map[string]struct{})
	s.mu.Unlock()
	return s.state.DeleteAllInstances()
}
