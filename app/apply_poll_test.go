package app

import (
	"claude-squad/session"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestApplyPollStatus(t *testing.T) {
	tests := []struct {
		name string
		r    instanceMetaResult
		want session.Status
	}{
		{"screen changing", instanceMetaResult{updated: true}, session.Running},
		{"screen still", instanceMetaResult{}, session.Ready},
		{"waiting for a person", instanceMetaResult{waiting: true}, session.Waiting},
		{"waiting, screen also changed", instanceMetaResult{waiting: true, updated: true}, session.Waiting},
		// A prompt that auto-yes answers is handled exactly as before: it never shows
		// as waiting, and a changing screen is still running.
		{"auto-yes prompt, screen changed", instanceMetaResult{waiting: true, hasPrompt: true, updated: true}, session.Running},
		{"auto-yes prompt, screen still", instanceMetaResult{waiting: true, hasPrompt: true}, session.Ready},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inst, err := session.NewInstance(session.InstanceOptions{Title: "a", Path: ".", Program: "echo"})
			require.NoError(t, err)
			inst.SetStatus(session.Ready)
			tt.r.instance = inst
			applyPoll(tt.r)
			require.Equal(t, tt.want, inst.Status)
		})
	}
}

// Leaving the prompt (answering it) puts the agent back to running and then ready.
func TestApplyPollWaitingClears(t *testing.T) {
	inst, err := session.NewInstance(session.InstanceOptions{Title: "a", Path: ".", Program: "echo"})
	require.NoError(t, err)
	applyPoll(instanceMetaResult{instance: inst, waiting: true})
	require.Equal(t, session.Waiting, inst.Status)
	applyPoll(instanceMetaResult{instance: inst, updated: true})
	require.Equal(t, session.Running, inst.Status)
	applyPoll(instanceMetaResult{instance: inst})
	require.Equal(t, session.Ready, inst.Status)
}
