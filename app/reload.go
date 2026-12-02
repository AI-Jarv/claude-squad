package app

import (
	"claude-squad/log"
	"claude-squad/session"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// storeCheckInterval is how often the dashboard looks at the state file to see whether
// another process has added, removed or changed an agent. A look is one stat.
const storeCheckInterval = 1500 * time.Millisecond

// storeTickMsg triggers a check of the stored list.
type storeTickMsg struct{}

func storeTickCmd() tea.Cmd {
	return tea.Tick(storeCheckInterval, func(time.Time) tea.Msg { return storeTickMsg{} })
}

// reloadStored brings the list in line with what other processes have done to the
// stored list: agents added elsewhere appear, agents removed elsewhere leave, and an
// agent paused, resumed or moved elsewhere is rebuilt from its stored state. It writes
// nothing, so the dashboard's own saves, which change the file too, find nothing to do.
//
// It returns whether the list changed.
func (m *home) reloadStored() bool {
	// Not under an overlay or while a name is being typed: the list under those must
	// not move. The stored list is read again at the next check.
	if m.state != stateDefault {
		return false
	}
	ext, err := m.storage.External(m.list.GetInstances())
	if err != nil {
		log.WarningLog.Printf("could not check the stored instances: %v", err)
		return false
	}
	if ext.Empty() {
		return false
	}

	selected := m.list.GetSelectedInstance()
	deferred := false

	for _, inst := range ext.Removed {
		// An instance being attached to is not taken from under the user: it goes when
		// they detach.
		if inst == m.attached {
			deferred = true
			continue
		}
		m.dropInstance(inst)
	}

	for _, row := range ext.Changed {
		old := m.findInstance(row.Title)
		if old == nil {
			continue
		}
		if old == m.attached {
			deferred = true
			continue
		}
		fresh, errs := m.storage.Restore([]session.InstanceData{row})
		for _, e := range errs {
			m.handleError(e)
		}
		if len(fresh) == 0 {
			continue
		}
		fresh[0].AutoYes = fresh[0].AutoYes || m.autoYes
		m.sizeInstance(fresh[0])
		m.list.ReplaceInstance(old, fresh[0])
		m.tabbedWindow.CleanupTerminalForInstance(old.Title)
		_ = old.Release()
		if selected == old {
			selected = fresh[0]
		}
	}

	if len(ext.Added) > 0 {
		added, errs := m.storage.Restore(ext.Added)
		for _, e := range errs {
			m.handleError(e)
		}
		for _, inst := range added {
			if m.autoYes {
				inst.AutoYes = true
			}
			m.sizeInstance(inst)
			m.list.AddInstance(inst)()
		}
	}

	// The same agent stays selected, whatever moved around it, if it is still there.
	if selected != nil {
		m.list.SelectInstance(selected)
	}
	if deferred {
		m.storage.Recheck()
	}
	return true
}

// dropInstance removes an instance another process has deleted, leaving its session,
// worktree and branch alone: they are not ours to clean up. Only this process's
// connection to the session is closed.
func (m *home) dropInstance(inst *session.Instance) {
	m.list.RemoveInstance(inst)
	m.tabbedWindow.CleanupTerminalForInstance(inst.Title)
	if err := inst.Release(); err != nil {
		log.WarningLog.Printf("closing the connection to removed instance %s: %v", inst.Title, err)
	}
}

func (m *home) findInstance(title string) *session.Instance {
	for _, inst := range m.list.GetInstances() {
		if inst.Title == title {
			return inst
		}
	}
	return nil
}

// sizeInstance gives an instance restored while the dashboard runs the size of the
// panes, as the window size event gives it to the ones present from the start, so its
// Preview is laid out right from the first frame.
func (m *home) sizeInstance(inst *session.Instance) {
	w, h := m.tabbedWindow.GetPreviewSize()
	if w <= 0 || h <= 0 || !inst.Started() || inst.Paused() {
		return
	}
	if err := inst.SetPreviewSize(w, h); err != nil {
		log.WarningLog.Printf("could not size instance %s: %v", inst.Title, err)
	}
}
