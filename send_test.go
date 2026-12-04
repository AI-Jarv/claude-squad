package main

import (
	"testing"
	"time"

	"claude-squad/session"
)

func TestTargetedSendSelectsOneLiveGeneration(t *testing.T) {
	created := time.Unix(1234, 0).UTC()
	row := session.InstanceData{Title: "pilot", CreatedAt: created, Status: session.Running}
	lookalike := row
	lookalike.Title = "pilot-2"
	got, err := sendRow([]session.InstanceData{lookalike, row}, "pilot", created)
	if err != nil || got.Title != row.Title {
		t.Fatalf("expected exact pilot, got %q, %v", got.Title, err)
	}
	for _, test := range []struct {
		name     string
		rows     []session.InstanceData
		title    string
		expected time.Time
	}{
		{"prefix", []session.InstanceData{lookalike}, "pilot", created},
		{"duplicate", []session.InstanceData{row, row}, "pilot", created},
		{"replaced", []session.InstanceData{row}, "pilot", created.Add(-time.Second)},
		{"paused", []session.InstanceData{{Title: "pilot", CreatedAt: created, Status: session.Paused}}, "pilot", created},
		{"reservation", []session.InstanceData{{Title: "pilot", CreatedAt: created, Creating: true}}, "pilot", created},
		{"tmux alias", []session.InstanceData{{Title: "a.b", CreatedAt: created}, {Title: "a_b", CreatedAt: created}}, "a.b", created},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := sendRow(test.rows, test.title, test.expected); err == nil {
				t.Fatal("accepted an unavailable or ambiguous target")
			}
		})
	}
}
