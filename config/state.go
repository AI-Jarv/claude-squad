package config

import (
	"claude-squad/log"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
// reads, changes and rewrites it.
const LockFileName = StateFileName + ".lock"

// LoadState loads the state from disk. If it cannot be done, we return the default state.
//
// The copy it returns is a snapshot. Writers do not save that snapshot back: they go
// through UpdateState, which re-reads the file under the lock, so a snapshot that has
// gone stale cannot erase what another process wrote.
func LoadState() *State {
	configDir, err := GetConfigDir()
	if err != nil {
		log.ErrorLog.Printf("failed to get config directory: %v", err)
		return DefaultState()
	}

	state, exists, err := readStateFile(filepath.Join(configDir, StateFileName))
	if err != nil {
		log.ErrorLog.Printf("failed to read state file: %v", err)
		return DefaultState()
	}
	if !exists {
		// Create the file. Under the lock, so a file another process created in the
		// meantime is kept, not overwritten with defaults.
		if saveErr := UpdateState(func(*State) error { return nil }); saveErr != nil {
			log.WarningLog.Printf("failed to save default state: %v", saveErr)
		}
	}
	return state
}

// readStateFile reads and parses the state file. A missing file is the default state
// with exists=false. A file that cannot be read or parsed is an error: a caller that
// is about to write must not mistake it for an empty state.
func readStateFile(statePath string) (state *State, exists bool, err error) {
	data, err := os.ReadFile(statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultState(), false, nil
		}
		return nil, false, fmt.Errorf("failed to read state file: %w", err)
	}

	state = DefaultState()
	if err := json.Unmarshal(data, state); err != nil {
		return nil, true, fmt.Errorf("failed to parse state file: %w", err)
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
	if err := os.Chmod(tmpPath, 0644); err != nil {
		cleanup()
		return fmt.Errorf("failed to set state file mode: %w", err)
	}
	if err := os.Rename(tmpPath, statePath); err != nil {
		cleanup()
		return fmt.Errorf("failed to replace state file: %w", err)
	}
	return nil
}

// UpdateState is the one way the state file is changed. Under the state lock it
// reads the file as it is now, applies fn, and writes the result atomically. If fn
// returns an error, or the file cannot be parsed, nothing is written.
//
// fn must not call UpdateState or anything that does: the lock is not reentrant.
func UpdateState(fn func(state *State) error) error {
	configDir, err := GetConfigDir()
	if err != nil {
		return fmt.Errorf("failed to get config directory: %w", err)
	}
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	unlock, err := lockStateFile(filepath.Join(configDir, LockFileName))
	if err != nil {
		return err
	}
	defer unlock()

	statePath := filepath.Join(configDir, StateFileName)
	state, _, err := readStateFile(statePath)
	if err != nil {
		return err
	}
	if err := fn(state); err != nil {
		return err
	}
	return writeStateFile(statePath, state)
}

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
	return s.SaveInstances(json.RawMessage("[]"))
}

// AppState interface implementation

// GetHelpScreensSeen returns the bitmask of seen help screens
func (s *State) GetHelpScreensSeen() uint32 {
	return s.HelpScreensSeen
}

// SetHelpScreensSeen updates the bitmask of seen help screens. Only that field is
// written: the instance data is kept as it is on disk, not as this process last read it.
func (s *State) SetHelpScreensSeen(seen uint32) error {
	err := UpdateState(func(current *State) error {
		current.HelpScreensSeen = seen
		return nil
	})
	if err != nil {
		return err
	}
	s.HelpScreensSeen = seen
	return nil
}
