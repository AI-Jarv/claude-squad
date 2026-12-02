package session

import (
	"claude-squad/config"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingState counts the times the state file is read or written through
// UpdateInstances, which is how Storage reads it.
type countingState struct {
	*config.State
	calls int
}

func (c *countingState) UpdateInstances(fn func(json.RawMessage) (json.RawMessage, error)) error {
	c.calls++
	return c.State.UpdateInstances(fn)
}

var (
	extT0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	extA  = InstanceData{Title: "a", Branch: "x/a", Status: Paused, Program: "claude", CreatedAt: extT0}
	extB  = InstanceData{Title: "b", Branch: "x/b", Status: Paused, Program: "claude", CreatedAt: extT0.Add(time.Minute)}
)

// settle lets the state file get old enough for its stamp to be trusted.
func settle() { time.Sleep(stampSettleTime + 30*time.Millisecond) }

func held(rows ...InstanceData) []*Instance {
	out := make([]*Instance, len(rows))
	for i, r := range rows {
		out[i] = heldInstance(r)
	}
	return out
}

func TestExternalNothingChanged(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA, extB)
	dashboard := loaded(t)

	ext, err := dashboard.External(held(extA, extB))
	require.NoError(t, err)
	assert.True(t, ext.Empty())
}

func TestExternalAddedElsewhere(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA)
	dashboard := loaded(t)
	h := held(extA)

	writeStateFileDirectly(t, extA, extB) // `claude-squad new` made b
	ext, err := dashboard.External(h)
	require.NoError(t, err)
	require.Len(t, ext.Added, 1)
	assert.Equal(t, "b", ext.Added[0].Title)
	assert.Empty(t, ext.Removed)
	assert.Empty(t, ext.Changed)
}

func TestExternalRemovedElsewhere(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA, extB)
	dashboard := loaded(t)
	h := held(extA, extB)

	writeStateFileDirectly(t, extA)
	ext, err := dashboard.External(h)
	require.NoError(t, err)
	require.Len(t, ext.Removed, 1)
	assert.Equal(t, "b", ext.Removed[0].Title)
	assert.Empty(t, ext.Added)
}

// A row this process never saw stored is not another writer's to remove: it is the
// one a user is naming, or one being made by this process.
func TestExternalNeverStoredIsNotRemoved(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA)
	dashboard := loaded(t)

	ext, err := dashboard.External(append(held(extA), heldInstance(extB)))
	require.NoError(t, err)
	assert.True(t, ext.Empty(), "b was never stored, so it is not removed")
}

func TestExternalInstanceBeingStartedIsLeftAlone(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA, extB)
	dashboard := loaded(t)
	b := heldInstance(extB)
	b.Status = Loading

	writeStateFileDirectly(t, extA) // deleted elsewhere while this process starts it
	ext, err := dashboard.External([]*Instance{heldInstance(extA), b})
	require.NoError(t, err)
	assert.True(t, ext.Empty())
}

func TestExternalTitleUsedAgainIsARemovalAndAnAddition(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA)
	dashboard := loaded(t)
	h := held(extA)

	again := extA
	again.CreatedAt = extT0.Add(time.Hour)
	writeStateFileDirectly(t, again)
	ext, err := dashboard.External(h)
	require.NoError(t, err)
	require.Len(t, ext.Removed, 1)
	require.Len(t, ext.Added, 1)
	assert.Equal(t, again.CreatedAt, ext.Added[0].CreatedAt)
}

func TestExternalChangesThatMatter(t *testing.T) {
	running := extA
	running.Status = Running

	t.Run("paused elsewhere", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, running)
		dashboard := loaded(t)
		h := held(running)

		writeStateFileDirectly(t, extA)
		ext, err := dashboard.External(h)
		require.NoError(t, err)
		require.Len(t, ext.Changed, 1)
		assert.Equal(t, Paused, ext.Changed[0].Status)
	})
	t.Run("resumed elsewhere", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, extA)
		dashboard := loaded(t)
		h := held(extA)

		writeStateFileDirectly(t, running)
		ext, err := dashboard.External(h)
		require.NoError(t, err)
		require.Len(t, ext.Changed, 1)
	})
	t.Run("a reservation that finishes", func(t *testing.T) {
		realStorage(t)
		reservation := extA
		reservation.Creating = true
		writeStateFileDirectly(t, reservation)
		dashboard := loaded(t)
		h := held(reservation)

		writeStateFileDirectly(t, running) // the creator finished
		ext, err := dashboard.External(h)
		require.NoError(t, err)
		require.Len(t, ext.Changed, 1)
		assert.False(t, ext.Changed[0].Creating)
	})
	t.Run("moved to another worktree", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, running)
		dashboard := loaded(t)
		h := held(running)

		moved := running
		moved.Worktree.WorktreePath = "/seat2/wt/a"
		writeStateFileDirectly(t, moved)
		ext, err := dashboard.External(h)
		require.NoError(t, err)
		require.Len(t, ext.Changed, 1)
	})
	t.Run("what each process observes is not a change", func(t *testing.T) {
		realStorage(t)
		writeStateFileDirectly(t, running)
		dashboard := loaded(t)
		h := held(running)

		ready := running
		ready.Status = Ready
		ready.DiffStats.Added = 40
		ready.UpdatedAt = extT0.Add(time.Hour)
		writeStateFileDirectly(t, ready)
		ext, err := dashboard.External(h)
		require.NoError(t, err)
		assert.True(t, ext.Empty())
	})
}

// The dashboard's own saves change the state file; they must come back as no change,
// or each save would be followed by a reload of the list.
func TestExternalIgnoresTheCallersOwnSaves(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA, extB)
	dashboard := loaded(t)
	h := held(extA, extB)

	h[0].Height, h[0].Width = 40, 150
	require.NoError(t, dashboard.SyncInstances(h))
	moved := h[1]
	require.NoError(t, dashboard.UpdateInstance(moved))
	h[0].Status = Running
	require.NoError(t, dashboard.SyncInstances(h))

	ext, err := dashboard.External(h)
	require.NoError(t, err)
	assert.True(t, ext.Empty(), "got %+v", ext)

	// Its own insert of a new instance, too.
	c := InstanceData{Title: "c", Status: Paused, CreatedAt: extT0.Add(2 * time.Hour)}
	require.NoError(t, dashboard.InsertInstanceData(c, 0))
	ext, err = dashboard.External(append(h, heldInstance(c)))
	require.NoError(t, err)
	assert.True(t, ext.Empty(), "got %+v", ext)
}

// With nothing changed the file is not read: asking every second or two is one stat.
func TestExternalDoesNotReadAnUnchangedFile(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA)
	cs := &countingState{State: config.LoadState()}
	dashboard, err := NewStorage(cs)
	require.NoError(t, err)
	_, err = dashboard.LoadInstancesRaw()
	require.NoError(t, err)
	h := held(extA)
	settle()

	_, err = dashboard.External(h)
	require.NoError(t, err)
	reads := cs.calls
	require.Equal(t, 1, reads, "the first check reads the file")

	for i := 0; i < 5; i++ {
		ext, err := dashboard.External(h)
		require.NoError(t, err)
		assert.True(t, ext.Empty())
	}
	assert.Equal(t, reads, cs.calls, "an unchanged file is not read again")

	writeStateFileDirectly(t, extA, extB)
	ext, err := dashboard.External(h)
	require.NoError(t, err)
	assert.Len(t, ext.Added, 1)
	assert.Equal(t, reads+1, cs.calls, "a changed file is read once")
}

// A caller that could not act on what it was told asks again, whether or not the file
// has changed.
func TestExternalRecheck(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA, extB)
	dashboard := loaded(t)
	h := held(extA, extB)
	writeStateFileDirectly(t, extA)
	settle()

	ext, err := dashboard.External(h)
	require.NoError(t, err)
	require.Len(t, ext.Removed, 1)

	again, err := dashboard.External(h)
	require.NoError(t, err)
	assert.True(t, again.Empty(), "the same change is not reported twice")

	dashboard.Recheck()
	again, err = dashboard.External(h)
	require.NoError(t, err)
	assert.Len(t, again.Removed, 1, "after Recheck it is")
}

// Two writes in quick succession, of the same size, are both seen: a stamp of a file
// that was just written is not trusted.
func TestExternalSeesAWriteRightAfterAnother(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA)
	dashboard := loaded(t)

	running := extA
	running.Status = Running
	for i := 0; i < 5; i++ {
		// Resumed elsewhere, then paused again at once: same size, moments apart.
		writeStateFileDirectly(t, running)
		ext, err := dashboard.External(held(extA))
		require.NoError(t, err)
		require.Len(t, ext.Changed, 1, "round %d, resumed", i)
		dashboard.setBase(running) // the caller has applied it

		writeStateFileDirectly(t, extA)
		ext, err = dashboard.External(held(running))
		require.NoError(t, err)
		require.Len(t, ext.Changed, 1, "round %d, paused again", i)
		dashboard.setBase(extA)
	}
}

func TestRestoreRecordsTheRowsAsStored(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, extA)
	dashboard := loaded(t)
	h := held(extA)

	writeStateFileDirectly(t, extA, extB)
	ext, err := dashboard.External(h)
	require.NoError(t, err)
	require.Len(t, ext.Added, 1)

	restored, errs := dashboard.Restore(ext.Added)
	require.Empty(t, errs)
	require.Len(t, restored, 1)
	assert.Equal(t, "b", restored[0].Title)
	assert.True(t, restored[0].Started())
	assert.True(t, restored[0].Paused())

	// b is now held and known stored: deleting it elsewhere is a removal.
	h = append(h, restored[0])
	writeStateFileDirectly(t, extA)
	ext, err = dashboard.External(h)
	require.NoError(t, err)
	require.Len(t, ext.Removed, 1)
	assert.Equal(t, "b", ext.Removed[0].Title)
}

func TestRestoreShowsAReservationAsCreating(t *testing.T) {
	realStorage(t)
	reservation := extA
	reservation.Creating = true
	writeStateFileDirectly(t, reservation)
	dashboard := loaded(t)

	restored, errs := dashboard.Restore([]InstanceData{reservation})
	require.Empty(t, errs)
	require.Len(t, restored, 1)
	assert.True(t, restored[0].Creating())
}
