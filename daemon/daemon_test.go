package daemon

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"claude-squad/config"
	"claude-squad/log"
	"claude-squad/session"
)

func TestMain(m *testing.M) {
	log.Initialize(false)
	defer log.Close()

	os.Exit(m.Run())
}

// The daemon leaves out an entry another process is still creating: what it loaded
// for it is the reservation, which it must neither poll nor save.
func TestWithoutReservations(t *testing.T) {
	load := func(title string, creating bool) *session.Instance {
		instance, err := session.FromInstanceData(session.InstanceData{
			Title: title, Status: session.Paused, Creating: creating, CreatedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("FromInstanceData(%s): %v", title, err)
		}
		return instance
	}
	paused, reservation := load("paused", false), load("reservation", true)

	kept := withoutReservations([]*session.Instance{reservation, paused})
	if len(kept) != 1 || kept[0] != paused {
		t.Fatalf("withoutReservations kept %d instances, want only the paused one", len(kept))
	}
}

// The daemon starts while another process is creating "new". When it stops, it
// saves what it loaded: that must not put its AutoYes, or anything else of the
// reservation it saw, over the entry the creator has finished since.
func TestDaemonDoesNotWriteOverAReservation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	created := time.Now()
	rows := []session.InstanceData{
		{Title: "old", Status: session.Paused, CreatedAt: created},
		{Title: "new", Status: session.Paused, Creating: true, CreatedAt: created},
	}
	store := func() {
		raw, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		if err := config.LoadState().SaveInstances(raw); err != nil {
			t.Fatal(err)
		}
	}
	store()

	storage, err := session.NewStorage(config.LoadState())
	if err != nil {
		t.Fatal(err)
	}
	instances, err := loadInstances(storage)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 1 || instances[0].Title != "old" || !instances[0].AutoYes {
		t.Fatalf("loadInstances = %d instances, want only \"old\", with AutoYes", len(instances))
	}

	// The creator finishes.
	rows[1].Creating = false
	rows[1].Program = "claude"
	store()

	if err := saveInstances(storage, instances); err != nil {
		t.Fatal(err)
	}
	var stored []session.InstanceData
	if err := json.Unmarshal(config.LoadState().GetInstances(), &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].Title != "old" || stored[1].Title != "new" {
		t.Fatalf("stored = %+v, want old and new", stored)
	}
	if !stored[0].AutoYes {
		t.Error("the daemon's AutoYes was not saved for the instance it serves")
	}
	if stored[1].AutoYes || stored[1].Creating || stored[1].Program != "claude" {
		t.Errorf("the creator's entry was written over: %+v", stored[1])
	}
}
