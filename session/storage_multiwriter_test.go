package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"claude-squad/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// secondStorage is another writer on the same state file: a Storage with its own
// snapshot, as a second process would have.
func secondStorage(t *testing.T) *Storage {
	t.Helper()
	s, err := NewStorage(config.LoadState())
	require.NoError(t, err)
	return s
}

func TestInsertInstanceData(t *testing.T) {
	t.Run("two inserters at one below the limit: exactly one gets the last slot", func(t *testing.T) {
		a := realStorage(t)
		seed := make([]InstanceData, 0, 9)
		for i := 0; i < 9; i++ {
			seed = append(seed, InstanceData{Title: fmt.Sprintf("seed%d", i)})
		}
		writeStateFileDirectly(t, seed...)
		b := secondStorage(t)

		const limit = 10
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, s := range []*Storage{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = s.InsertInstanceData(InstanceData{Title: fmt.Sprintf("new%d", i)}, limit)
			}()
		}
		wg.Wait()

		won, lost := 0, 0
		for _, err := range errs {
			switch {
			case err == nil:
				won++
			case errors.Is(err, ErrInstanceLimit):
				lost++
			default:
				t.Fatalf("unexpected error: %v", err)
			}
		}
		assert.Equal(t, 1, won)
		assert.Equal(t, 1, lost)
		assert.Len(t, titlesOnDisk(t), limit)
	})

	t.Run("many inserters, no limit: none is lost", func(t *testing.T) {
		realStorage(t)
		const n = 20
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			s := secondStorage(t)
			wg.Add(1)
			go func() {
				defer wg.Done()
				assert.NoError(t, s.InsertInstanceData(InstanceData{Title: fmt.Sprintf("agent%d", i)}, 0))
			}()
		}
		wg.Wait()
		assert.Len(t, titlesOnDisk(t), n)
	})

	t.Run("refuses a stored title, and a title with the same tmux name", func(t *testing.T) {
		s := realStorage(t)
		writeStateFileDirectly(t, InstanceData{Title: "Engine Builder", Status: Paused})

		err := s.InsertInstanceData(InstanceData{Title: "Engine Builder"}, 10)
		assert.ErrorIs(t, err, ErrTitleExists)
		err = s.InsertInstanceData(InstanceData{Title: "EngineBuilder"}, 10)
		assert.ErrorIs(t, err, ErrTitleExists, "whitespace is removed from the tmux name")

		writeStateFileDirectly(t, InstanceData{Title: "v1.2"})
		err = s.InsertInstanceData(InstanceData{Title: "v1_2"}, 10)
		assert.ErrorIs(t, err, ErrTitleExists, "dots become underscores in the tmux name")
		assert.Equal(t, []string{"v1.2"}, titlesOnDisk(t))
	})
}

func TestStaleWritersDoNotUndoOtherWriters(t *testing.T) {
	t.Run("a sync after another writer's delete leaves the entry deleted", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, InstanceData{Title: "keep"}, InstanceData{Title: "gone"})
		dashboard := secondStorage(t)
		_, err := dashboard.LoadInstancesRaw() // records what this process saw stored
		require.NoError(t, err)

		require.NoError(t, secondStorage(t).DeleteInstance("gone"))

		require.NoError(t, dashboard.SyncInstances([]*Instance{started("keep", "b"), started("gone", "b")}))
		assert.Equal(t, []string{"keep"}, titlesOnDisk(t))
	})

	t.Run("a sync inserts an instance this process has just created", func(t *testing.T) {
		dashboard := realStorage(t)
		writeStateFileDirectly(t, InstanceData{Title: "external"})

		require.NoError(t, dashboard.SyncInstances([]*Instance{started("mine", "b")}))
		assert.ElementsMatch(t, []string{"external", "mine"}, titlesOnDisk(t))

		// Once stored it is known: deleted elsewhere, it is not re-added.
		require.NoError(t, secondStorage(t).DeleteInstance("mine"))
		require.NoError(t, dashboard.SyncInstances([]*Instance{started("mine", "b")}))
		assert.Equal(t, []string{"external"}, titlesOnDisk(t))
	})

	t.Run("a delete from a stale snapshot removes only its own entry", func(t *testing.T) {
		dashboard := realStorage(t)
		writeStateFileDirectly(t, InstanceData{Title: "a"}, InstanceData{Title: "b"})
		dashboard = secondStorage(t)

		require.NoError(t, secondStorage(t).InsertInstanceData(InstanceData{Title: "added-later"}, 10))

		require.NoError(t, dashboard.DeleteInstance("a"))
		assert.Equal(t, []string{"b", "added-later"}, titlesOnDisk(t))

		assert.Error(t, dashboard.DeleteInstance("a"), "deleting a missing entry is still an error")
	})

	t.Run("an update from a stale snapshot does not re-add or drop anything", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, InstanceData{Title: "a"}, InstanceData{Title: "b"})
		daemon := secondStorage(t)

		other := secondStorage(t)
		require.NoError(t, other.DeleteInstance("b"))
		require.NoError(t, other.InsertInstanceData(InstanceData{Title: "c"}, 10))

		missing, _, err := daemon.UpdateInstancesData([]InstanceData{{Title: "a", Status: Ready}, {Title: "b", Status: Ready}})
		require.NoError(t, err)
		assert.Equal(t, []string{"b"}, missing)
		assert.Equal(t, []string{"a", "c"}, titlesOnDisk(t))
	})

	t.Run("a stale help-screen save keeps the list", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, InstanceData{Title: "a"})
		stale := config.LoadState()

		require.NoError(t, secondStorage(t).InsertInstanceData(InstanceData{Title: "added-later"}, 10))

		require.NoError(t, stale.SetHelpScreensSeen(7))
		assert.Equal(t, []string{"a", "added-later"}, titlesOnDisk(t))
		assert.Equal(t, uint32(7), config.LoadState().GetHelpScreensSeen())
	})

	t.Run("a save of the list keeps the help-screen field another writer set", func(t *testing.T) {
		s := realStorage(t)
		require.NoError(t, config.LoadState().SetHelpScreensSeen(3))

		require.NoError(t, s.InsertInstanceData(InstanceData{Title: "a"}, 10))
		assert.Equal(t, uint32(3), config.LoadState().GetHelpScreensSeen())
	})
}

// rowsOnDisk reads the stored entries from the state FILE, keyed by title.
func rowsOnDisk(t *testing.T) map[string]InstanceData {
	t.Helper()
	dir, err := config.GetConfigDir()
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, config.StateFileName))
	require.NoError(t, err)
	var wrapper struct {
		Instances []InstanceData `json:"instances"`
	}
	require.NoError(t, json.Unmarshal(raw, &wrapper))
	rows := make(map[string]InstanceData, len(wrapper.Instances))
	for _, d := range wrapper.Instances {
		rows[d.Title] = d
	}
	return rows
}

// loaded returns a Storage that has read the stored list, as the dashboard and the
// daemon have after LoadInstances, without starting any tmux session.
func loaded(t *testing.T) *Storage {
	t.Helper()
	s := secondStorage(t)
	_, err := s.LoadInstancesRaw()
	require.NoError(t, err)
	return s
}

func heldInstance(d InstanceData) *Instance {
	return &Instance{Title: d.Title, Path: d.Path, Branch: d.Branch, Status: d.Status,
		Height: d.Height, Width: d.Width, CreatedAt: d.CreatedAt, Program: d.Program, started: true}
}

func TestStaleRowsDoNotOverwriteNewerOnes(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	original := InstanceData{Title: "lane", Branch: "x/lane", Status: Running, Program: "claude", CreatedAt: t1}

	t.Run("a sync that changed nothing does not undo another writer's pause", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, original)
		dashboard := loaded(t)

		paused := original
		paused.Status = Paused
		missing, _, err := loaded(t).UpdateInstancesData([]InstanceData{paused})
		require.NoError(t, err)
		require.Empty(t, missing)

		// The dashboard still holds it as running; so does a daemon at shutdown.
		require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(original)}))
		assert.Equal(t, Paused, rowsOnDisk(t)["lane"].Status)

		// Its observed status flickering between running and ready changes nothing either.
		ready := original
		ready.Status = Ready
		require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(ready)}))
		missing, _, err = dashboard.UpdateInstancesData([]InstanceData{ready})
		require.NoError(t, err)
		require.Empty(t, missing)
		assert.Equal(t, Paused, rowsOnDisk(t)["lane"].Status)

		// A field the dashboard did change is written, without touching the pause.
		resized := heldInstance(original)
		resized.Height, resized.Width = 40, 150
		require.NoError(t, dashboard.SyncInstances([]*Instance{resized}))
		row := rowsOnDisk(t)["lane"]
		assert.Equal(t, Paused, row.Status)
		assert.Equal(t, 40, row.Height)
		assert.Equal(t, 150, row.Width)
	})

	t.Run("a sync does not undo another writer's resume", func(t *testing.T) {
		realStorage(t)
		paused := original
		paused.Status = Paused
		writeStateFileDirectly(t, paused)
		dashboard := loaded(t)

		_, _, err := loaded(t).UpdateInstancesData([]InstanceData{original}) // resumed elsewhere
		require.NoError(t, err)

		require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(paused)}))
		assert.Equal(t, Running, rowsOnDisk(t)["lane"].Status)
	})

	t.Run("a pause or resume this process made is written", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, original)
		dashboard := loaded(t)

		paused := original
		paused.Status = Paused
		require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(paused)}))
		assert.Equal(t, Paused, rowsOnDisk(t)["lane"].Status)

		require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(original)}))
		assert.Equal(t, Running, rowsOnDisk(t)["lane"].Status)

		ready := original
		ready.Status = Ready
		require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(ready)}))
		assert.Equal(t, Ready, rowsOnDisk(t)["lane"].Status, "the observed status of a running entry is refreshed")
	})

	t.Run("a title deleted and created again is a different instance: not updated, not deleted", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, original)
		dashboard := loaded(t)
		daemon := loaded(t)

		other := loaded(t)
		require.NoError(t, other.DeleteInstance("lane"))
		replacement := InstanceData{Title: "lane", Branch: "x/lane-2", Status: Running, Program: "codex", CreatedAt: t2,
			Worktree: GitWorktreeData{WorktreePath: "/new/worktree", BranchName: "x/lane-2"}}
		require.NoError(t, other.InsertInstanceData(replacement, 10))

		stale := heldInstance(original)
		stale.Height = 99 // even with a change of its own
		require.NoError(t, dashboard.SyncInstances([]*Instance{stale}))

		gone, replaced, err := daemon.UpdateInstancesData([]InstanceData{original})
		require.NoError(t, err)
		assert.Empty(t, gone)
		assert.Equal(t, []string{"lane"}, replaced, "replaced, not gone: recover must not stop its session")

		err = dashboard.DeleteInstanceData(original)
		assert.ErrorIs(t, err, ErrInstanceReplaced)

		row := rowsOnDisk(t)["lane"]
		assert.True(t, row.CreatedAt.Equal(t2))
		assert.Equal(t, "codex", row.Program)
		assert.Equal(t, "/new/worktree", row.Worktree.WorktreePath)
		assert.Equal(t, 0, row.Height)

		// The holder of the replacement can delete it.
		require.NoError(t, other.DeleteInstanceData(replacement))
		assert.Empty(t, rowsOnDisk(t))
	})

	t.Run("a new instance does not take over a stored one with its title", func(t *testing.T) {
		dashboard := realStorage(t)
		writeStateFileDirectly(t, original)

		mine := InstanceData{Title: "lane", Branch: "x/mine", Status: Running, CreatedAt: t2}
		require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(mine)}))
		assert.Equal(t, "x/lane", rowsOnDisk(t)["lane"].Branch)
	})

	t.Run("recover's raw load counts as having seen the entries", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, original)
		recoverer := secondStorage(t)
		rows, err := recoverer.LoadInstancesRaw()
		require.NoError(t, err)

		paused := original
		paused.Status = Paused
		_, _, err = loaded(t).UpdateInstancesData([]InstanceData{paused}) // paused while recover worked
		require.NoError(t, err)

		rows[0].Program = "claude --continue"
		missing, _, err := recoverer.UpdateInstancesData(rows)
		require.NoError(t, err)
		require.Empty(t, missing)
		row := rowsOnDisk(t)["lane"]
		assert.Equal(t, Paused, row.Status)
		assert.Equal(t, "claude --continue", row.Program)
	})

	t.Run("one save holding the same new title twice stores it once", func(t *testing.T) {
		dashboard := realStorage(t)
		require.NoError(t, dashboard.SyncInstances([]*Instance{started("twin", "b1"), started("twin", "b2")}))
		assert.Equal(t, []string{"twin"}, titlesOnDisk(t))
	})
}

func TestInsertRefusesAColonClash(t *testing.T) {
	s := realStorage(t)
	writeStateFileDirectly(t, InstanceData{Title: "fleet:builder"})
	assert.ErrorIs(t, s.InsertInstanceData(InstanceData{Title: "fleet_builder"}, 10), ErrTitleExists)
	assert.ErrorIs(t, s.InsertInstanceData(InstanceData{Title: "fleet.builder"}, 10), ErrTitleExists)
}

func TestSyncSavesTheCallersOrder(t *testing.T) {
	t.Run("a move is saved", func(t *testing.T) {
		s := realStorage(t)
		a, b, c := started("a", "b"), started("b", "b"), started("c", "b")
		require.NoError(t, s.SyncInstances([]*Instance{a, b, c}))
		require.NoError(t, s.SyncInstances([]*Instance{c, a, b}))
		assert.Equal(t, []string{"c", "a", "b"}, titlesOnDisk(t))
	})

	t.Run("entries the caller does not hold keep their places", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, InstanceData{Title: "a"}, InstanceData{Title: "foreign1"}, InstanceData{Title: "b"}, InstanceData{Title: "foreign2"}, InstanceData{Title: "c"})
		s := secondStorage(t)
		require.NoError(t, s.SyncInstances([]*Instance{started("c", "b"), started("a", "b"), started("b", "b")}))
		assert.Equal(t, []string{"c", "foreign1", "a", "foreign2", "b"}, titlesOnDisk(t))
	})
}

func TestANewInstanceMayReuseATitleDeletedElsewhere(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	realStorage(t)
	old := InstanceData{Title: "lane", Branch: "x/old", CreatedAt: t1}
	writeStateFileDirectly(t, old)
	dashboard := loaded(t)

	require.NoError(t, secondStorage(t).DeleteInstance("lane")) // deleted by another writer

	// Still held by the dashboard, the old one stays deleted...
	require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(old)}))
	assert.Empty(t, titlesOnDisk(t))

	// ...but a new instance under that title is new, and is saved.
	fresh := InstanceData{Title: "lane", Branch: "x/new", CreatedAt: t1.Add(time.Hour)}
	require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(fresh)}))
	assert.Equal(t, "x/new", rowsOnDisk(t)["lane"].Branch)
}

// LoadInstances parks an instance whose tmux session is gone as paused. That is an
// observation: it must not be written over another writer's recovery of the instance.
func TestALoadTimePauseIsNotThisProcessesDecision(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	running := InstanceData{Title: "lane", Status: Running, CreatedAt: t1}
	parked := running
	parked.Status = Paused

	realStorage(t)
	writeStateFileDirectly(t, running)
	dashboard := secondStorage(t)
	dashboard.setBase(parked) // what LoadInstances records after parking it

	_, _, err := loaded(t).UpdateInstancesData([]InstanceData{running}) // recover restarts it
	require.NoError(t, err)

	require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(parked)}))
	assert.Equal(t, Running, rowsOnDisk(t)["lane"].Status)
}

// After this process deletes an instance, a save that still holds it (the list is
// updated after the delete) must not put it back.
func TestADeletedInstanceStillHeldIsNotReinserted(t *testing.T) {
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	realStorage(t)
	doomed := InstanceData{Title: "doomed", CreatedAt: t1}
	writeStateFileDirectly(t, doomed, InstanceData{Title: "keep", CreatedAt: t1})
	dashboard := loaded(t)

	require.NoError(t, dashboard.DeleteInstanceData(doomed))
	require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(doomed), started("keep", "b")}))
	gone, _, err := dashboard.UpdateInstancesData([]InstanceData{doomed})
	require.NoError(t, err)
	assert.Equal(t, []string{"doomed"}, gone)
	assert.Equal(t, []string{"keep"}, titlesOnDisk(t))

	// A new instance under the same title is still accepted.
	fresh := InstanceData{Title: "doomed", CreatedAt: t1.Add(time.Hour)}
	require.NoError(t, dashboard.SyncInstances([]*Instance{heldInstance(fresh)}))
	assert.ElementsMatch(t, []string{"keep", "doomed"}, titlesOnDisk(t))
}
