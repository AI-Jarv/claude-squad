package session

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateInstancesDataAgainstRealState(t *testing.T) {
	t.Run("rewrites only the named entry and keeps the rest, in order", func(t *testing.T) {
		s := realStorage(t)
		writeStateFileDirectly(t,
			InstanceData{Title: "a", Branch: "x/a", Status: Running},
			InstanceData{Title: "b", Branch: "x/b", Status: Running},
			InstanceData{Title: "c", Branch: "x/c", Status: Paused},
		)

		missing, _, err := s.UpdateInstancesData([]InstanceData{{Title: "b", Branch: "x/b", Status: Ready}})
		require.NoError(t, err)
		assert.Empty(t, missing)

		assert.Equal(t, []string{"a", "b", "c"}, titlesOnDisk(t))
	})

	t.Run("an entry that was not recovered is not dropped", func(t *testing.T) {
		s := realStorage(t)
		writeStateFileDirectly(t,
			InstanceData{Title: "recovered", Status: Running},
			InstanceData{Title: "failed", Status: Running},
		)

		// recover passes only the instances it actually restarted.
		missing, _, err := s.UpdateInstancesData([]InstanceData{{Title: "recovered", Status: Running}})
		require.NoError(t, err)
		assert.Empty(t, missing)

		assert.ElementsMatch(t, []string{"recovered", "failed"}, titlesOnDisk(t))
	})

	t.Run("reads the state file, not the copy this process loaded at start", func(t *testing.T) {
		s := realStorage(t) // loads an empty state into memory
		writeStateFileDirectly(t,
			InstanceData{Title: "mine", Status: Running},
			InstanceData{Title: "theirs", Status: Running},
		)

		missing, _, err := s.UpdateInstancesData([]InstanceData{{Title: "mine", Status: Ready}})
		require.NoError(t, err)
		assert.Empty(t, missing)

		assert.Equal(t, []string{"mine", "theirs"}, titlesOnDisk(t))
	})

	t.Run("an entry deleted by another writer is reported, not re-added", func(t *testing.T) {
		s := realStorage(t)
		writeStateFileDirectly(t, InstanceData{Title: "a", Status: Running})

		missing, _, err := s.UpdateInstancesData([]InstanceData{{Title: "a", Status: Ready}, {Title: "deleted", Status: Running}})
		require.NoError(t, err)

		assert.Equal(t, []string{"deleted"}, missing)
		assert.Equal(t, []string{"a"}, titlesOnDisk(t))
	})

	t.Run("empty state and no updates are not an error", func(t *testing.T) {
		s := realStorage(t)
		missing, _, err := s.UpdateInstancesData(nil)
		require.NoError(t, err)
		assert.Empty(t, missing)
		assert.Empty(t, titlesOnDisk(t))
	})
}
