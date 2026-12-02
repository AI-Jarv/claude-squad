package app

import (
	"claude-squad/config"
	"claude-squad/session"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func homeWithAgents(t *testing.T, n, limit int) *home {
	t.Helper()
	h := newSizedHome(t)
	h.appConfig = &config.Config{InstanceLimit: limit}
	for i := 0; i < n; i++ {
		inst, err := session.NewInstance(session.InstanceOptions{Title: "a", Path: ".", Program: "echo"})
		require.NoError(t, err)
		h.list.AddInstance(inst)
	}
	return h
}

func TestDefaultLimitIsTenAsUpstream(t *testing.T) {
	require.NoError(t, homeWithAgents(t, 9, 0).checkInstanceLimit())
	err := homeWithAgents(t, 10, 0).checkInstanceLimit()
	require.Error(t, err)
	require.Contains(t, err.Error(), "10")
}

func TestConfiguredLimitIsUsedByTheDashboard(t *testing.T) {
	require.NoError(t, homeWithAgents(t, 10, 40).checkInstanceLimit(), "an eleventh agent is allowed")
	require.NoError(t, homeWithAgents(t, 39, 40).checkInstanceLimit())
	err := homeWithAgents(t, 40, 40).checkInstanceLimit()
	require.Error(t, err)
	require.Contains(t, err.Error(), "40")
	require.Contains(t, err.Error(), "instance_limit", "the message names the setting")
}

// Losing the last slot to another process (claude-squad new) while the dashboard
// starts an agent comes back from the stored list as ErrInstanceLimit: it names the
// setting like every other refusal at the limit.
func TestLimitRefusalFromTheStoredListNamesTheSetting(t *testing.T) {
	h := newSizedHome(t)
	refused := fmt.Errorf("%w (%d)", session.ErrInstanceLimit, 10)
	hinted := h.withLimitHint(refused)
	require.ErrorIs(t, hinted, session.ErrInstanceLimit)
	require.Contains(t, hinted.Error(), "instance_limit")
	require.Contains(t, hinted.Error(), "(10)")

	other := fmt.Errorf("%w: lane", session.ErrTitleExists)
	require.Equal(t, other, h.withLimitHint(other), "other errors are left as they are")
}

func TestLimitWithoutConfigIsTheDefault(t *testing.T) {
	h := homeWithAgents(t, 10, 0)
	h.appConfig = nil
	require.Error(t, h.checkInstanceLimit())
}
