package session

import (
	"errors"
	"fmt"
	"sync"
	"testing"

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
		dashboard.markKnown("keep", "gone") // as LoadInstances does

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

		missing, err := daemon.UpdateInstancesData([]InstanceData{{Title: "a", Status: Ready}, {Title: "b", Status: Ready}})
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
