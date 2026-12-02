package session

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReplaceInstancesDataAgainstRealState(t *testing.T) {
	t.Run("rewrites only the named entry and keeps the rest, in order", func(t *testing.T) {
		s := realStorage(t)
		writeStateFileDirectly(t,
			InstanceData{Title: "a", Branch: "x/a", Status: Running},
			InstanceData{Title: "b", Branch: "x/b", Status: Running},
			InstanceData{Title: "c", Branch: "x/c", Status: Paused},
		)

		require.NoError(t, s.ReplaceInstancesData([]InstanceData{{Title: "b", Branch: "x/b", Status: Ready}}))

		assert.Equal(t, []string{"a", "b", "c"}, titlesOnDisk(t))
	})

	t.Run("an entry that was not recovered is not dropped", func(t *testing.T) {
		s := realStorage(t)
		writeStateFileDirectly(t,
			InstanceData{Title: "recovered", Status: Running},
			InstanceData{Title: "failed", Status: Running},
		)

		// recover passes only the instances it actually restarted.
		require.NoError(t, s.ReplaceInstancesData([]InstanceData{{Title: "recovered", Status: Running}}))

		assert.ElementsMatch(t, []string{"recovered", "failed"}, titlesOnDisk(t))
	})

	t.Run("reads the state file, not the copy this process loaded at start", func(t *testing.T) {
		s := realStorage(t) // loads an empty state into memory
		writeStateFileDirectly(t,
			InstanceData{Title: "mine", Status: Running},
			InstanceData{Title: "theirs", Status: Running},
		)

		require.NoError(t, s.ReplaceInstancesData([]InstanceData{{Title: "mine", Status: Ready}}))

		assert.Equal(t, []string{"mine", "theirs"}, titlesOnDisk(t))
	})

	t.Run("an updated entry with no stored counterpart is appended", func(t *testing.T) {
		s := realStorage(t)
		writeStateFileDirectly(t, InstanceData{Title: "a", Status: Running})

		require.NoError(t, s.ReplaceInstancesData([]InstanceData{{Title: "new", Status: Running}}))

		assert.Equal(t, []string{"a", "new"}, titlesOnDisk(t))
	})

	t.Run("empty state and no updates are not an error", func(t *testing.T) {
		s := realStorage(t)
		require.NoError(t, s.ReplaceInstancesData(nil))
		assert.Empty(t, titlesOnDisk(t))
	})
}
