package config

import (
	"bytes"
	"claude-squad/log"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	StateFileName     = "state.json"
	InstancesFileName = "instances.json"
)

// InstanceStorage handles instance-related operations
type InstanceStorage interface {
	// SaveInstances saves the raw instance data
	SaveInstances(instancesJSON json.RawMessage) error
	// GetInstances returns the raw instance data
	GetInstances() json.RawMessage
	// DeleteAllInstances removes all stored instances
	DeleteAllInstances() error
	// UpdateInstances applies fn to the instance data as it is in the state file
	// right now, under the state lock, and stores what fn returns. If fn returns an
	// error nothing is written.
	UpdateInstances(fn func(stored json.RawMessage) (json.RawMessage, error)) error
}

// AppState handles application-level state
type AppState interface {
	// GetHelpScreensSeen returns the bitmask of seen help screens
	GetHelpScreensSeen() uint32
	// SetHelpScreensSeen updates the bitmask of seen help screens
	SetHelpScreensSeen(seen uint32) error
}

// StateManager combines instance storage and app state management
type StateManager interface {
	InstanceStorage
	AppState
}

// State represents the application state that persists between sessions
type State struct {
	// HelpScreensSeen is a bitmask tracking which help screens have been shown
	HelpScreensSeen uint32 `json:"help_screens_seen"`
	// Instances stores the serialized instance data as raw JSON
	InstancesData json.RawMessage `json:"instances"`
}

// DefaultState returns the default state
func DefaultState() *State {
	return &State{
		HelpScreensSeen: 0,
		InstancesData:   json.RawMessage("[]"),
	}
}

// LockFileName is the advisory lock every writer of the state file holds while it
// reads, changes and rewrites it. It sits beside the state file itself; if that is
// reached through a symbolic link, beside the link's target, under the target's name.
const LockFileName = StateFileName + ".lock"

// ErrStateCorrupt means the state file exists but cannot be parsed. Nothing is
// written over such a file except by ResetState.
var ErrStateCorrupt = errors.New("state file cannot be parsed")

// lockTimeout is how long a writer waits for the state lock before giving up. The
// lock is held for one read and one write, so a wait this long means its holder is
// stopped or stuck; failing is better than freezing the caller for good.
var lockTimeout = 10 * time.Second

// LoadState loads the state from disk. If it cannot be done, we return the default state.
//
// The copy it returns is a snapshot. Writers do not save that snapshot back: they go
// through UpdateState, which re-reads the file under the lock, so a snapshot that has
// gone stale cannot erase what another process wrote.
func LoadState() *State {
	state, err := LoadStateStrict()
	if err != nil {
		log.ErrorLog.Printf("failed to load state: %v", err)
		return DefaultState()
	}
	return state
}

// LoadStateStrict is LoadState for callers that must not mistake a state file they
// cannot read for an empty one: it returns the error.
func LoadStateStrict() (*State, error) {
	configDir, err := GetConfigDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get config directory: %w", err)
	}

	state, exists, err := readStateFile(filepath.Join(configDir, StateFileName))
	if err != nil {
		return nil, err
	}
	if !exists {
		// Create the file. Under the lock, and returning what is there under the
		// lock: if another process created the file in the meantime, it is kept and
		// it is what the caller gets.
		saveErr := UpdateState(func(current *State) error {
			state = &State{HelpScreensSeen: current.HelpScreensSeen, InstancesData: current.InstancesData}
			return nil
		})
		if saveErr != nil {
			log.WarningLog.Printf("failed to save default state: %v", saveErr)
		}
	}
	return state, nil
}

// readStateFile reads and parses the state file. A missing file is the default state
// with exists=false, and so is a file of zero length, which is what an interrupted
// write by a version that did not write atomically leaves behind. A file that cannot
// be read or parsed is an error: a caller that is about to write must not mistake it
// for an empty state.
func readStateFile(statePath string) (state *State, exists bool, err error) {
	data, err := os.ReadFile(statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultState(), false, nil
		}
		return nil, false, fmt.Errorf("failed to read state file: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return DefaultState(), false, nil
	}

	state = DefaultState()
	if err := json.Unmarshal(data, state); err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrStateCorrupt, err)
	}
	if len(state.InstancesData) == 0 {
		state.InstancesData = json.RawMessage("[]")
	}
	return state, true, nil
}

// writeStateFile replaces the state file atomically: it writes a temporary file in
// the same directory and renames it over the old one, so a reader sees either the
// old contents or the new, never a partial file.
func writeStateFile(statePath string, state *State) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal state: %w", err)
	}

	// Temporary files left by a writer that was killed before its rename. Only the
	// lock holder creates them, and the caller holds the lock, so none is in use.
	if stale, err := filepath.Glob(filepath.Join(filepath.Dir(statePath), StateFileName+".tmp-*")); err == nil {
		for _, name := range stale {
			_ = os.Remove(name)
		}
	}

	tmp, err := os.CreateTemp(filepath.Dir(statePath), StateFileName+".tmp-*")
	if err != nil {
		return fmt.Errorf("failed to create temporary state file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return fmt.Errorf("failed to write state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return fmt.Errorf("failed to flush state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("failed to close temporary state file: %w", err)
	}
	// Keep the mode of the file being replaced, so a state file its owner has made
	// private stays private. A new file gets the mode the old code created it with.
	mode := os.FileMode(0644)
	if info, err := os.Stat(statePath); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		cleanup()
		return fmt.Errorf("failed to set state file mode: %w", err)
	}
	if err := os.Rename(tmpPath, statePath); err != nil {
		cleanup()
		return fmt.Errorf("failed to replace state file: %w", err)
	}
	// Flush the directory so the rename itself survives a crash. Best effort: not
	// every platform or filesystem allows it.
	if dir, err := os.Open(filepath.Dir(statePath)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// UpdateState is the one way the state file is changed. Under the state lock it
// reads the file as it is now, applies fn, and writes the result atomically. If fn
// returns an error, or the file cannot be parsed, nothing is written.
//
// fn must not call UpdateState or anything that does: the lock is not reentrant.
func UpdateState(fn func(state *State) error) error {
	return updateState(fn, false)
}

// ResetState replaces the stored instance data with an empty list. Unlike every
// other write it also works on a state file that cannot be parsed: that file is
// moved aside, to state.json.corrupt-<time>, and a default state is written.
func ResetState() error {
	return updateState(func(current *State) error {
		current.InstancesData = json.RawMessage("[]")
		return nil
	}, true)
}

func updateState(fn func(state *State) error, replaceCorrupt bool) error {
	configDir, err := GetConfigDir()
	if err != nil {
		return fmt.Errorf("failed to get config directory: %w", err)
	}
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	// Resolve symbolic links first, in the directory and in the file itself. The
	// write must go to the link's target: renaming over the link would replace it
	// with a regular file and leave the target stale. And the lock must sit beside
	// the real file: two paths that reach the same state file through different
	// links must take the same lock.
	if resolved, err := filepath.EvalSymlinks(configDir); err == nil {
		configDir = resolved
	}
	statePath := filepath.Join(configDir, StateFileName)
	if resolved, err := filepath.EvalSymlinks(statePath); err == nil {
		statePath = resolved
	}

	unlock, err := lockStateFile(statePath + ".lock")
	if err != nil {
		return err
	}
	defer unlock()

	state, _, err := readStateFile(statePath)
	if err != nil {
		if !replaceCorrupt || !errors.Is(err, ErrStateCorrupt) {
			return err
		}
		aside := fmt.Sprintf("%s.corrupt-%s", statePath, time.Now().Format("20060102-150405"))
		if renameErr := os.Rename(statePath, aside); renameErr != nil {
			return fmt.Errorf("failed to move the unreadable state file aside: %w", renameErr)
		}
		log.WarningLog.Printf("state file could not be parsed; moved it to %s", aside)
		state = DefaultState()
	}
	if err := fn(state); err != nil {
		return err
	}
	return writeStateFile(statePath, state)
}

// Stamp identifies a version of the state file cheaply: its modification time and its
// size, and where the system has one, its inode. Every writer replaces the file by
// renaming a new one over it, so the inode changes even when a filesystem dates files
// too coarsely to tell two writes apart. Reading the stamp costs one stat.
type Stamp struct {
	ModNano int64
	Size    int64
	Inode   uint64
}

// StateFileStamp returns the stamp of the state file. A file that does not exist has
// the zero stamp.
func StateFileStamp() (Stamp, error) {
	configDir, err := GetConfigDir()
	if err != nil {
		return Stamp{}, fmt.Errorf("failed to get config directory: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(configDir); err == nil {
		configDir = resolved
	}
	statePath := filepath.Join(configDir, StateFileName)
	if resolved, err := filepath.EvalSymlinks(statePath); err == nil {
		statePath = resolved
	}
	info, err := os.Stat(statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return Stamp{}, nil
		}
		return Stamp{}, fmt.Errorf("failed to stat state file: %w", err)
	}
	return Stamp{ModNano: info.ModTime().UnixNano(), Size: info.Size(), Inode: inodeOf(info)}, nil
}

// InstancesStamp is the stamp of the file the instances are stored in.
func (s *State) InstancesStamp() (Stamp, error) { return StateFileStamp() }

// SaveState replaces the whole state file with state. Prefer UpdateState: a caller
// holding an old copy overwrites whatever was written since it read.
func SaveState(state *State) error {
	return UpdateState(func(current *State) error {
		*current = *state
		return nil
	})
}

// InstanceStorage interface implementation

// SaveInstances replaces the stored instance data. Only that field is written: the
// rest of the file is kept as it is on disk.
func (s *State) SaveInstances(instancesJSON json.RawMessage) error {
	return s.UpdateInstances(func(json.RawMessage) (json.RawMessage, error) {
		return instancesJSON, nil
	})
}

// UpdateInstances applies fn to the instance data as it is in the state file right
// now, under the state lock, and stores what fn returns.
func (s *State) UpdateInstances(fn func(stored json.RawMessage) (json.RawMessage, error)) error {
	var result json.RawMessage
	err := UpdateState(func(current *State) error {
		updated, err := fn(current.InstancesData)
		if err != nil {
			return err
		}
		current.InstancesData = updated
		result = updated
		return nil
	})
	if err != nil {
		return err
	}
	s.InstancesData = result
	return nil
}

// GetInstances returns the raw instance data
func (s *State) GetInstances() json.RawMessage {
	return s.InstancesData
}

// DeleteAllInstances removes all stored instances
func (s *State) DeleteAllInstances() error {
	if err := ResetState(); err != nil {
		return err
	}
	s.InstancesData = json.RawMessage("[]")
	return nil
}

// AppState interface implementation

// GetHelpScreensSeen returns the bitmask of seen help screens
func (s *State) GetHelpScreensSeen() uint32 {
	return s.HelpScreensSeen
}

// SetHelpScreensSeen marks help screens as seen. The bits are added to the bitmask
// as it is in the state file, under the lock, so two processes marking different
// screens both keep theirs; a bit is never cleared. Only that field is written: the
// instance data is kept as it is on disk, not as this process last read it.
func (s *State) SetHelpScreensSeen(seen uint32) error {
	var result uint32
	err := UpdateState(func(current *State) error {
		current.HelpScreensSeen |= seen
		result = current.HelpScreensSeen
		return nil
	})
	if err != nil {
		return err
	}
	s.HelpScreensSeen = result
	return nil
}
