package session

import (
	"claude-squad/session/tmux"
	"errors"
	"fmt"
)

// ErrSessionExists means a tmux session with the new instance's session name is
// already running although no stored instance has that name. Its name alone proves
// neither its repository nor its owner, so it is not adopted.
var ErrSessionExists = errors.New("a tmux session with that name already exists")

// CreateOptions describes an instance to create and start.
type CreateOptions struct {
	InstanceOptions
	// Limit is the most entries the stored list may hold, this one included
	// (limit <= 0 means no limit).
	Limit int
}

// CreateInstance makes a new instance from opts and starts it with StartNewInstance.
// The program is taken as given: resolving a profile or a default is the caller's.
func CreateInstance(storage *Storage, opts CreateOptions) (*Instance, error) {
	return createInstance(storage, opts, tmux.NewTmuxSession)
}

// createInstance is CreateInstance with the tmux session constructor given, so that a
// test of it can never reach a real tmux server.
func createInstance(storage *Storage, opts CreateOptions, newSession func(title, program string) *tmux.TmuxSession) (*Instance, error) {
	instance, err := NewInstance(opts.InstanceOptions)
	if err != nil {
		return nil, err
	}
	if instance.Title != "" {
		if instance.Program, err = ExpandLane(instance.Program, instance.Title); err != nil {
			return nil, err
		}
	}
	instance.AutoYes = opts.AutoYes
	instance.tmuxSession = newSession(instance.Title, instance.Program)
	if err := StartNewInstance(storage, instance, opts.Limit); err != nil {
		return nil, err
	}
	return instance, nil
}

// StartNewInstance is the one way a new instance is created and started, for the
// dashboard (which already holds the instance it is naming) and for anything else
// (see CreateInstance). In order:
//
//  1. It reserves the title in the stored list, under the state lock. This fails with
//     ErrTitleExists if any stored entry, paused or dead ones too, has the title or a
//     title with the same tmux session name, and with ErrInstanceLimit at the limit.
//     Nothing has been created at that point.
//  2. It refuses, with ErrSessionExists, a live tmux session of that name.
//  3. It starts the instance: branch, worktree, tmux session. A branch name that is
//     already a branch is refused (git.ErrBranchExists) unless the instance was told
//     to use that branch.
//  4. It writes the instance's real state over the reservation.
//
// If anything after step 1 fails, it removes exactly what it made (see undoCreate)
// and the reservation, and the error names anything it could not remove. The tmux
// session is killed by the id it was given at creation, never by name.
//
// The reservation is stored as a PAUSED entry, marked Creating, that carries the
// planned branch and worktree path. Paused is the one state every other reader leaves
// alone: loading the list does not attach to or start anything for it, `recover`
// skips it, and the daemon does not poll it. Until step 4 the entry says the branch
// is not this instance's to delete, so killing a reservation never deletes a branch;
// which also holds for a program that does not know the Creating mark.
//
// A process that loaded the reservation holds that paused copy, not the real state.
// The Creating mark is how it knows: Storage.Refresh replaces the copy once the
// creator has finished, and until then the instance cannot be resumed. Killing it
// there removes the reservation and nothing else (Storage.DeleteReservation,
// Instance.Kill): that process made none of it, and a session of that name may be
// the orphan step 2 refuses. That is how the leftover of a creator that died
// part-way is cleared; what the creator had made by then stays, for the user to
// check. A live creator whose reservation was removed finds it gone, or replaced, at
// step 4 and undoes its own work.
func StartNewInstance(storage *Storage, instance *Instance, limit int) error {
	if instance.Title == "" {
		return fmt.Errorf("instance title cannot be empty")
	}
	if instance.started {
		return fmt.Errorf("instance %s is already started", instance.Title)
	}
	// The title is final here: give the agent its lane before it is reserved, saved or started.
	program, err := ExpandLane(instance.Program, instance.Title)
	if err != nil {
		return err
	}
	instance.Program = program
	if err := instance.planWorktree(); err != nil {
		return err
	}

	reserved := instance.ToInstanceData()
	reserved.Status = Paused
	reserved.Creating = true
	reserved.Worktree.IsExistingBranch = true
	if err := storage.InsertInstanceData(reserved, limit); err != nil {
		return err
	}
	unreserve := func(err error) error {
		if delErr := storage.DeleteInstanceData(reserved); delErr != nil {
			return fmt.Errorf("%w (its list entry was not removed: %v)", err, delErr)
		}
		return err
	}

	if instance.tmuxSession == nil {
		instance.tmuxSession = tmux.NewTmuxSession(instance.Title, instance.Program)
	}
	if instance.tmuxSession.DoesSessionExist() {
		return unreserve(fmt.Errorf("%w: %s", ErrSessionExists, tmux.SessionName(instance.Title)))
	}

	// Start undoes what it made if it fails.
	if err := instance.Start(true); err != nil {
		return unreserve(err)
	}

	gone, replaced, err := storage.UpdateInstancesData([]InstanceData{instance.ToInstanceData()})
	switch {
	case err != nil:
		err = fmt.Errorf("failed to save instance %s: %w", instance.Title, err)
	case len(replaced) > 0:
		// The session of this name may be the other instance's by now. The undo
		// below kills this creator's own session by its id, or none.
		err = fmt.Errorf("%w: %s", ErrInstanceReplaced, instance.Title)
	case len(gone) > 0:
		// Another writer deleted the reservation: the instance stays deleted.
		err = fmt.Errorf("instance %s was removed from the list while it was being created", instance.Title)
	default:
		return nil
	}
	if undoErr := instance.undoCreate(); undoErr != nil {
		err = fmt.Errorf("%w (%v)", err, undoErr)
	}
	instance.started = false
	if len(gone) > 0 || len(replaced) > 0 {
		return err
	}
	return unreserve(err)
}
