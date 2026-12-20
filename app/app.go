package app

import (
	"claude-squad/config"
	"claude-squad/keys"
	"claude-squad/log"
	"claude-squad/session"
	"claude-squad/session/git"
	"claude-squad/ui"
	"claude-squad/ui/overlay"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
	"golang.org/x/term"
)

// withLimitHint adds the way out to a refusal at the limit that came from the stored
// list (another process took the last slot while this one was starting an instance).
func (m *home) withLimitHint(err error) error {
	if errors.Is(err, session.ErrInstanceLimit) {
		return fmt.Errorf("%w (the instance_limit setting in config.json)", err)
	}
	return err
}

// checkInstanceLimit returns an error naming the setting when the list is full.
func (m *home) checkInstanceLimit() error {
	limit := m.appConfig.GetInstanceLimit()
	if m.list.NumInstances() >= limit {
		return fmt.Errorf("you can't create more than %d instances (the instance_limit setting in config.json)", limit)
	}
	return nil
}

// Run is the main entrypoint into the application.
func Run(ctx context.Context, program string, autoYes bool) error {
	p := tea.NewProgram(
		newHome(ctx, program, autoYes),
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(), // Mouse scroll
	)
	_, err := p.Run()
	return err
}

type state int

const (
	stateDefault state = iota
	// stateNew is the state when the user is creating a new instance.
	stateNew
	// statePrompt is the state when the user is entering a prompt.
	statePrompt
	// stateHelp is the state when a help screen is displayed.
	stateHelp
	// stateConfirm is the state when a confirmation modal is displayed.
	stateConfirm
	// stateProject is the state when "n" or "N" asks which project the new agent belongs to.
	stateProject
	// stateSearch is the state when the list's search box is open.
	stateSearch
)

type home struct {
	ctx context.Context

	// diffSched decides which agents get a git diff on each metadata tick.
	diffSched diffScheduler

	// -- Storage and Configuration --

	program string
	autoYes bool
	// quitSaveFailed is set when the save on quit has failed once.
	quitSaveFailed bool
	// lastWindowSize is the last size bubbletea reported. An attach resizes every
	// session to the real terminal and bubbletea reports no change when it ends, so the
	// sizes are put back from this, at once, when an attach returns.
	lastWindowSize tea.WindowSizeMsg
	// attached is the instance the user is attached to, if any. Another process may
	// remove or change it meanwhile; the list is not changed under the attach.
	attached *session.Instance
	// lastEsc is when Escape was last pressed on the list: a second press within escQuitWindow quits.
	lastEsc time.Time

	// storage is the interface for saving/loading data to/from the app's state
	storage *session.Storage
	// appConfig stores persistent application configuration
	appConfig *config.Config
	// appState stores persistent application state like seen help screens
	appState config.AppState

	// -- State --

	// state is the current discrete state of the application
	state state
	// newInstanceFinalizer is called when the state is stateNew and then you press enter.
	// It registers the new instance in the list after the instance has been started.
	newInstanceFinalizer func()

	// promptAfterName tracks if we should enter prompt mode after naming
	promptAfterName bool

	// keySent is used to manage underlining menu items
	keySent bool

	// instanceStarting is true while a background instance start is in progress.
	// Prevents double-submission and guards against interacting with a not-yet-started instance.
	instanceStarting bool
	// startingInstance holds a reference to the instance being started in the background.
	startingInstance *session.Instance

	// -- UI Components --

	// list displays the list of instances
	list *ui.List
	// menu displays the bottom menu
	menu *ui.Menu
	// tabbedWindow displays the tabbed window with preview and diff panes
	tabbedWindow *ui.TabbedWindow
	// errBox displays error messages
	errBox *ui.ErrBox
	// global spinner instance. we plumb this down to where it's needed
	spinner spinner.Model
	// textInputOverlay handles text input with state
	textInputOverlay *overlay.TextInputOverlay
	// textOverlay displays text information
	textOverlay *overlay.TextOverlay
	// confirmationOverlay displays confirmation modals
	confirmationOverlay *overlay.ConfirmationOverlay
	// projectPicker asks which project a new agent belongs to (the pool's project list).
	projectPicker *overlay.ProjectPicker
	// pickProjects are the rows the picker shows; pickPrompt is true when "N" opened it.
	pickProjects []project
	pickPrompt   bool
	// newRepo is the repository the instance being created goes in, and whose branches "N" offers.
	newRepo string
}

func newHome(ctx context.Context, program string, autoYes bool) *home {
	// Load application config
	appConfig := config.LoadConfig()

	// Load application state
	appState := config.LoadState()

	// Initialize storage
	storage, err := session.NewStorage(appState)
	if err != nil {
		fmt.Printf("Failed to initialize storage: %v\n", err)
		os.Exit(1)
	}

	h := &home{
		ctx:          ctx,
		spinner:      spinner.New(spinner.WithSpinner(spinner.MiniDot)),
		menu:         ui.NewMenu(),
		tabbedWindow: ui.NewTabbedWindow(ui.NewPreviewPane(), ui.NewDiffPane(), ui.NewTerminalPane()),
		errBox:       ui.NewErrBox(),
		storage:      storage,
		appConfig:    appConfig,
		program:      program,
		autoYes:      autoYes,
		state:        stateDefault,
		appState:     appState,
	}
	h.list = ui.NewList(&h.spinner, autoYes)
	if appConfig != nil {
		h.list.SetBranchPrefix(appConfig.BranchPrefix)
	}

	// Load saved instances
	instances, err := storage.LoadInstances()
	if err != nil {
		fmt.Printf("Failed to load instances: %v\n", err)
		os.Exit(1)
	}

	// Add loaded instances to the list
	for _, instance := range instances {
		// Call the finalizer immediately.
		h.list.AddInstance(instance)()
		if autoYes {
			instance.AutoYes = true
		}
	}

	return h
}

// updateHandleWindowSizeEvent sets the sizes of the components.
// The components will try to render inside their bounds.
func (m *home) updateHandleWindowSizeEvent(msg tea.WindowSizeMsg) {
	m.lastWindowSize = msg
	// List takes 30% of width, preview takes 70%
	listWidth := int(float32(msg.Width) * 0.3)
	tabsWidth := msg.Width - listWidth

	// Menu takes 10% of height, list and window take 90%
	contentHeight := int(float32(msg.Height) * 0.9)
	menuHeight := msg.Height - contentHeight - 1     // minus 1 for error box
	m.errBox.SetSize(int(float32(msg.Width)*0.9), 1) // error box takes 1 row

	m.tabbedWindow.SetSize(tabsWidth, contentHeight)
	m.list.SetSize(listWidth, contentHeight)

	if m.textInputOverlay != nil {
		m.textInputOverlay.SetSize(int(float32(msg.Width)*0.6), int(float32(msg.Height)*0.4))
	}
	if m.textOverlay != nil {
		m.textOverlay.SetWidth(int(float32(msg.Width) * 0.6))
	}

	previewWidth, previewHeight := m.tabbedWindow.GetPreviewSize()
	if err := m.list.SetSessionPreviewSize(previewWidth, previewHeight); err != nil {
		log.ErrorLog.Print(err)
	}
	m.menu.SetSize(msg.Width, menuHeight)
}

func (m *home) Init() tea.Cmd {
	// Upon starting, we want to start the spinner. Whenever we get a spinner.TickMsg, we
	// update the spinner, which sends a new spinner.TickMsg. I think this lasts forever lol.
	return tea.Batch(
		m.spinner.Tick,
		func() tea.Msg {
			time.Sleep(100 * time.Millisecond)
			return previewTickMsg{}
		},
		tickUpdateMetadataCmd(&m.diffSched, m.snapshotActiveInstances(), m.list.GetSelectedInstance()),
		storeTickCmd(),
	)
}

func (m *home) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case hideErrMsg:
		m.errBox.Clear()
	case previewTickMsg:
		cmd := m.instanceChanged()
		return m, tea.Batch(
			cmd,
			func() tea.Msg {
				time.Sleep(100 * time.Millisecond)
				return previewTickMsg{}
			},
		)
	case storeTickMsg:
		if m.reloadStored() {
			return m, tea.Batch(tea.WindowSize(), m.instanceChanged(), storeTickCmd())
		}
		return m, storeTickCmd()
	case keyupMsg:
		m.menu.ClearKeydown()
		return m, nil
	case instanceStartDoneMsg:
		m.instanceStarting = false
		inst := msg.instance
		m.startingInstance = nil

		if msg.err != nil {
			// Start failed — remove the instance from the list and show the error. By
			// instance: a filter may have moved the selection to another agent since.
			m.list.KillInstance(inst)
			return m, tea.Batch(tea.WindowSize(), m.instanceChanged(), m.handleError(m.withLimitHint(msg.err)))
		}

		// Save after successful start.
		if err := m.storage.SyncInstances(m.list.GetInstances()); err != nil {
			return m, m.handleError(err)
		}

		if m.promptAfterName {
			m.state = statePrompt
			m.menu.SetState(ui.StatePrompt)
			m.textInputOverlay = overlay.NewTextInputOverlay("Enter prompt", "")
			m.promptAfterName = false
		} else {
			m.showHelpScreen(helpStart(inst), nil)
		}

		return m, tea.Batch(tea.WindowSize(), m.instanceChanged())
	case metadataUpdateDoneMsg:
		for _, r := range msg.results {
			// Skip instances that were paused while metadata was being computed
			if r.instance.Status == session.Paused {
				continue
			}
			applyPoll(r)
			if !r.diffed {
				// Counts only: an agent that is no longer selected drops the diff text it
				// kept while it was, so 100 agents do not each hold a diff in memory.
				if old := r.instance.GetDiffStats(); old != nil && old.Content != "" && r.instance != msg.selected {
					r.instance.SetDiffStats(&git.DiffStats{Added: old.Added, Removed: old.Removed})
				}
				continue
			}
			if r.diffStats != nil && r.diffStats.Error != nil {
				if !strings.Contains(r.diffStats.Error.Error(), "base commit SHA not set") {
					log.WarningLog.Printf("could not update diff stats: %v", r.diffStats.Error)
				}
				r.instance.SetDiffStats(nil)
			} else {
				r.instance.SetDiffStats(r.diffStats)
			}
		}
		return m, tickUpdateMetadataCmd(&m.diffSched, m.snapshotActiveInstances(), m.list.GetSelectedInstance())
	case tea.MouseMsg:
		// Handle mouse wheel events for scrolling the diff/preview pane
		if msg.Action == tea.MouseActionPress {
			if msg.Button == tea.MouseButtonWheelDown || msg.Button == tea.MouseButtonWheelUp {
				selected := m.list.GetSelectedInstance()
				if selected == nil || selected.Status == session.Paused {
					return m, nil
				}

				switch msg.Button {
				case tea.MouseButtonWheelUp:
					m.tabbedWindow.ScrollUp()
				case tea.MouseButtonWheelDown:
					m.tabbedWindow.ScrollDown()
				}
			}
		}
		return m, nil
	case branchSearchDebounceMsg:
		// Debounce timer fired — check if this is still the current filter version
		if m.textInputOverlay == nil {
			return m, nil
		}
		if msg.version != m.textInputOverlay.BranchFilterVersion() {
			return m, nil // stale, a newer debounce is pending
		}
		return m, m.runBranchSearch(msg.filter, msg.version)
	case branchSearchResultMsg:
		if m.textInputOverlay != nil {
			m.textInputOverlay.SetBranchResults(msg.branches, msg.version)
		}
		return m, nil
	case tea.KeyMsg:
		return m.handleKeyPress(msg)
	case tea.WindowSizeMsg:
		m.updateHandleWindowSizeEvent(msg)
		return m, nil
	case error:
		// Handle errors from confirmation actions
		return m, m.handleError(msg)
	case instanceChangedMsg:
		// Handle instance changed after confirmation action
		return m, m.instanceChanged()
	case instanceStartedMsg:
		// Select the instance that just started (or failed)
		m.list.SelectInstance(msg.instance)

		if msg.err != nil {
			m.list.KillInstance(msg.instance)
			return m, tea.Batch(m.handleError(m.withLimitHint(msg.err)), m.instanceChanged())
		}

		// Save after successful start
		if err := m.storage.SyncInstances(m.list.GetInstances()); err != nil {
			return m, m.handleError(err)
		}
		if m.autoYes {
			msg.instance.AutoYes = true
		}

		if msg.promptAfterName {
			m.state = statePrompt
			m.menu.SetState(ui.StatePrompt)
			m.textInputOverlay = m.newPromptOverlay()
		} else {
			// If instance has a prompt (set from Shift+N flow), wait for CLI
			// readiness before sending to avoid the prompt being lost.
			cmds := []tea.Cmd{tea.WindowSize(), m.instanceChanged()}
			if msg.instance.Prompt != "" {
				prompt := msg.instance.Prompt
				msg.instance.Prompt = ""
				instance := msg.instance
				cmds = append(cmds, func() tea.Msg {
					if !instance.WaitForCliReady(30 * time.Second) {
						return promptNotSentMsg{
							instance: instance,
							prompt:   prompt,
							err:      fmt.Errorf("prompt not sent: CLI did not become ready"),
						}
					}
					if err := instance.SendPrompt(prompt); err != nil {
						return promptNotSentMsg{instance: instance, prompt: prompt, err: err}
					}
					return nil
				})
			}
			m.menu.SetState(ui.StateDefault)
			m.showHelpScreen(helpStart(msg.instance), nil)
			return m, tea.Batch(cmds...)
		}

		return m, tea.Batch(tea.WindowSize(), m.instanceChanged())
	case promptNotSentMsg:
		// The prompt was not sent: keep it on the instance so it is not lost and
		// tell the user about the failure.
		msg.instance.Prompt = msg.prompt
		return m, m.handleError(msg.err)
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	}
	return m, nil
}

// escQuitWindow is how close together two Escapes must be to leave the dashboard.
const escQuitWindow = 600 * time.Millisecond

func (m *home) handleQuit() (tea.Model, tea.Cmd) {
	if err := m.storage.SyncInstances(m.list.GetInstances()); err != nil {
		// Show the error once. If the save can never succeed (a state file that
		// cannot be parsed, say) the user must still be able to leave: a second
		// quit goes ahead without saving.
		if !m.quitSaveFailed {
			m.quitSaveFailed = true
			return m, m.handleError(fmt.Errorf("%w -- quit again to leave without saving", err))
		}
		log.ErrorLog.Printf("quitting without saving instances: %v", err)
	}
	return m, tea.Quit
}

func (m *home) handleMenuHighlighting(msg tea.KeyMsg) (cmd tea.Cmd, returnEarly bool) {
	// Handle menu highlighting when you press a button. We intercept it here and immediately return to
	// update the ui while re-sending the keypress. Then, on the next call to this, we actually handle the keypress.
	if m.keySent {
		m.keySent = false
		return nil, false
	}
	if m.state == statePrompt || m.state == stateHelp || m.state == stateConfirm ||
		m.state == stateProject || m.state == stateSearch {
		return nil, false
	}
	// If it's in the global keymap, we should try to highlight it.
	name, ok := keys.GlobalKeyStringsMap[msg.String()]
	if !ok {
		return nil, false
	}

	if m.list.GetSelectedInstance() != nil && m.list.GetSelectedInstance().Paused() && name == keys.KeyEnter {
		return nil, false
	}
	if name == keys.KeyShiftDown || name == keys.KeyShiftUp {
		return nil, false
	}

	// Skip the menu highlighting if the key is not in the map or we are using the shift up and down keys.
	// TODO: cleanup: when you press enter on stateNew, we use keys.KeySubmitName. We should unify the keymap.
	if name == keys.KeyEnter && m.state == stateNew {
		name = keys.KeySubmitName
	}
	m.keySent = true
	return tea.Batch(
		func() tea.Msg { return msg },
		m.keydownCallback(name)), true
}

func (m *home) handleKeyPress(msg tea.KeyMsg) (mod tea.Model, cmd tea.Cmd) {
	cmd, returnEarly := m.handleMenuHighlighting(msg)
	if returnEarly {
		return m, cmd
	}

	if m.state == stateHelp {
		return m.handleHelpState(msg)
	}

	if m.state == stateProject {
		return m.handleProjectState(msg)
	}

	if m.state == stateSearch {
		return m.handleSearchState(msg)
	}

	if m.state == stateNew {
		// Handle quit commands first. Don't handle q because the user might want to type that.
		if msg.String() == "ctrl+c" {
			m.state = stateDefault
			m.promptAfterName = false
			m.list.Kill()
			return m, tea.Sequence(
				tea.WindowSize(),
				func() tea.Msg {
					m.menu.SetState(ui.StateDefault)
					return nil
				},
			)
		}

		instance := m.list.GetInstances()[m.list.NumInstances()-1]
		switch msg.Type {
		// Start the instance (enable previews etc) and go back to the main menu state.
		case tea.KeyEnter:
			if len(instance.Title) == 0 {
				return m, m.handleError(fmt.Errorf("title cannot be empty"))
			}

			// If promptAfterName, show prompt+branch overlay before starting
			if m.promptAfterName {
				m.promptAfterName = false
				m.state = statePrompt
				m.menu.SetState(ui.StatePrompt)
				m.textInputOverlay = m.newPromptOverlay()
				// Trigger initial branch search (no debounce, version 0)
				initialSearch := m.runBranchSearch("", m.textInputOverlay.BranchFilterVersion())
				return m, tea.Batch(tea.WindowSize(), initialSearch)
			}

			// Set Loading status and finalize into the list immediately
			instance.SetStatus(session.Loading)
			m.newInstanceFinalizer()
			m.promptAfterName = false
			m.state = stateDefault
			m.menu.SetState(ui.StateDefault)

			// Return a tea.Cmd that creates and starts the instance in the background.
			// The shared routine reserves the title in the stored list first, so it
			// refuses a name, tmux session or branch that is taken, and the limit.
			startCmd := func() tea.Msg {
				err := session.StartNewInstance(m.storage, instance, m.appConfig.GetInstanceLimit())
				return instanceStartedMsg{
					instance:        instance,
					err:             err,
					promptAfterName: false,
				}
			}

			return m, tea.Batch(tea.WindowSize(), m.instanceChanged(), startCmd)
		case tea.KeyRunes:
			if runewidth.StringWidth(instance.Title) >= 32 {
				return m, m.handleError(fmt.Errorf("title cannot be longer than 32 characters"))
			}
			if err := instance.SetTitle(instance.Title + string(msg.Runes)); err != nil {
				return m, m.handleError(err)
			}
		case tea.KeyBackspace:
			runes := []rune(instance.Title)
			if len(runes) == 0 {
				return m, nil
			}
			if err := instance.SetTitle(string(runes[:len(runes)-1])); err != nil {
				return m, m.handleError(err)
			}
		case tea.KeySpace:
			if err := instance.SetTitle(instance.Title + " "); err != nil {
				return m, m.handleError(err)
			}
		case tea.KeyEsc:
			m.list.Kill()
			m.state = stateDefault
			m.instanceChanged()

			return m, tea.Sequence(
				tea.WindowSize(),
				func() tea.Msg {
					m.menu.SetState(ui.StateDefault)
					return nil
				},
			)
		default:
		}
		return m, nil
	} else if m.state == statePrompt {
		// Handle cancel via ctrl+c before delegating to the overlay
		if msg.String() == "ctrl+c" {
			return m, m.cancelPromptOverlay()
		}

		// Use the new TextInputOverlay component to handle all key events
		shouldClose, branchFilterChanged := m.textInputOverlay.HandleKeyPress(msg)

		// Check if the form was submitted or canceled
		if shouldClose {
			selected := m.list.GetSelectedInstance()
			if selected == nil {
				return m, nil
			}

			if m.textInputOverlay.IsCanceled() {
				return m, m.cancelPromptOverlay()
			}

			if m.textInputOverlay.IsSubmitted() {
				prompt := m.textInputOverlay.GetValue()
				selectedBranch := m.textInputOverlay.GetSelectedBranch()
				selectedProgram := m.textInputOverlay.GetSelectedProgram()

				if !selected.Started() {
					// Shift+N flow: instance not started yet — set branch, start, then send prompt
					if selectedBranch != "" {
						selected.SetSelectedBranch(selectedBranch)
					}
					if selectedProgram != "" {
						selected.Program = selectedProgram
					}
					selected.Prompt = prompt

					// Finalize into list and start
					selected.SetStatus(session.Loading)
					m.newInstanceFinalizer()
					m.textInputOverlay = nil
					m.state = stateDefault
					m.menu.SetState(ui.StateDefault)

					startCmd := func() tea.Msg {
						err := session.StartNewInstance(m.storage, selected, m.appConfig.GetInstanceLimit())
						return instanceStartedMsg{
							instance:        selected,
							err:             err,
							promptAfterName: false,
							selectedBranch:  selectedBranch,
						}
					}

					return m, tea.Batch(tea.WindowSize(), m.instanceChanged(), startCmd)
				}

				// Regular flow: instance already running, just send prompt
				if err := selected.SendPrompt(prompt); err != nil {
					return m, m.handleError(err)
				}
			}

			// Close the overlay and reset state
			m.textInputOverlay = nil
			m.state = stateDefault
			return m, tea.Sequence(
				tea.WindowSize(),
				func() tea.Msg {
					m.menu.SetState(ui.StateDefault)
					m.showHelpScreen(helpStart(selected), nil)
					return nil
				},
			)
		}

		// Schedule a debounced branch search if the filter changed
		if branchFilterChanged {
			filter := m.textInputOverlay.BranchFilter()
			version := m.textInputOverlay.BranchFilterVersion()
			return m, m.scheduleBranchSearch(filter, version)
		}

		return m, nil
	}

	// Handle confirmation state
	if m.state == stateConfirm {
		shouldClose := m.confirmationOverlay.HandleKeyPress(msg)
		if shouldClose {
			m.state = stateDefault
			m.confirmationOverlay = nil
			return m, nil
		}
		return m, nil
	}

	// Exit scrolling mode when ESC is pressed and preview pane is in scrolling mode
	// Check if Escape key was pressed and we're not in the diff tab (meaning we're in preview tab)
	// Always check for escape key first to ensure it doesn't get intercepted elsewhere
	if msg.Type == tea.KeyEsc {
		// If the preview is in scroll mode, exit it, whatever tab is showing
		if m.tabbedWindow.IsPreviewInScrollMode() {
			// Use the selected instance from the list
			selected := m.list.GetSelectedInstance()
			err := m.tabbedWindow.ResetPreviewToNormalMode(selected)
			if err != nil {
				return m, m.handleError(err)
			}
			return m, m.instanceChanged()
		}
		// If in terminal tab and in scroll mode, exit scroll mode
		if m.tabbedWindow.IsInTerminalTab() && m.tabbedWindow.IsTerminalInScrollMode() {
			m.tabbedWindow.ResetTerminalToNormalMode()
			return m, m.instanceChanged()
		}
		// A filter that is on is cleared by Esc, so the whole list is back.
		if m.list.Filter() != "" {
			m.list.ClearFilter()
			return m, m.instanceChanged()
		}
	}

	// Escape twice leaves the dashboard, as q does; the agents keep running (Curtis, 2026-12-10).
	if msg.Type == tea.KeyEsc {
		now := time.Now()
		if !m.lastEsc.IsZero() && now.Sub(m.lastEsc) <= escQuitWindow {
			m.lastEsc = time.Time{}
			return m.handleQuit()
		}
		m.lastEsc = now
		return m, nil
	}
	m.lastEsc = time.Time{}

	// Handle quit commands first
	if msg.String() == "ctrl+c" || msg.String() == "q" {
		return m.handleQuit()
	}

	name, ok := keys.GlobalKeyStringsMap[msg.String()]
	if !ok {
		return m, nil
	}

	switch name {
	case keys.KeyHelp:
		return m.showHelpScreen(helpTypeGeneral{}, nil)
	case keys.KeySearch:
		// A fresh search: the box starts empty and the whole list shows while typing.
		m.list.SetFilter("")
		m.list.OpenSearch()
		m.state = stateSearch
		return m, m.instanceChanged()
	case keys.KeyPrompt, keys.KeyNew:
		if err := m.checkInstanceLimit(); err != nil {
			return m, m.handleError(err)
		}
		prompt := name == keys.KeyPrompt
		// With the pool's project list, ask which project first (Curtis, 2026-12-10: "n" asks which
		// project, then opens in that project folder and in that repo). Without it, as before.
		if projects := loadProjects(projectsFile()); len(projects) > 0 {
			names := make([]string, len(projects))
			for i, p := range projects {
				names[i] = p.name
			}
			m.pickProjects = projects
			m.pickPrompt = prompt
			m.projectPicker = overlay.NewProjectPicker(names)
			m.projectPicker.SetWidth(50)
			m.state = stateProject
			return m, nil
		}
		return m.startNewInstance(".", prompt)
	case keys.KeyUp:
		m.list.Up()
		return m, m.instanceChanged()
	case keys.KeyDown:
		m.list.Down()
		return m, m.instanceChanged()
	case keys.KeyShiftUp:
		m.tabbedWindow.ScrollUp()
		return m, m.instanceChanged()
	case keys.KeyShiftDown:
		m.tabbedWindow.ScrollDown()
		return m, m.instanceChanged()
	case keys.KeyTab:
		m.tabbedWindow.Toggle()
		m.menu.SetActiveTab(m.tabbedWindow.GetActiveTab())
		return m, m.instanceChanged()
	case keys.KeyKill:
		selected := m.list.GetSelectedInstance()
		if selected == nil || selected.Status == session.Loading {
			return m, nil
		}

		// An entry loaded while it was being created is brought up to date first,
		// so the kill removes what the instance really has. One that is still being
		// created is another process's: only its list entry is removed.
		if err := m.storage.Refresh(selected); errors.Is(err, session.ErrInstanceCreating) {
			return m, m.confirmAction(reservationKillMessage(selected), m.removeReservation(selected))
		} else if reservationEnded(err) {
			return m, tea.Batch(m.handleError(m.dropReservationRow(selected)), m.instanceChanged())
		} else if err != nil {
			return m, m.handleError(err)
		}

		// Create the kill action as a tea.Cmd
		killAction := func() tea.Msg {
			// Get worktree and check if branch is checked out
			worktree, err := selected.GetGitWorktree()
			if err != nil {
				return err
			}

			checkedOut, err := worktree.IsBranchCheckedOut()
			if err != nil {
				return err
			}

			if checkedOut {
				return fmt.Errorf("instance %s is currently checked out", selected.Title)
			}

			// Clean up terminal session for this instance
			m.tabbedWindow.CleanupTerminalForInstance(selected.Title)

			// Delete from storage first
			if err := m.storage.DeleteInstanceData(selected.ToInstanceData()); err != nil {
				return err
			}

			// Then kill the instance: this one, whichever row is selected by now.
			m.list.KillInstance(selected)
			return instanceChangedMsg{}
		}

		// Show confirmation modal
		message := fmt.Sprintf("[!] Kill session '%s'?", selected.Title)
		return m, m.confirmAction(message, killAction)
	case keys.KeySubmit:
		selected := m.list.GetSelectedInstance()
		if selected == nil || selected.Status == session.Loading {
			return m, nil
		}

		// Create the push action as a tea.Cmd
		pushAction := func() tea.Msg {
			// Default commit message with timestamp
			commitMsg := fmt.Sprintf("[claudesquad] update from '%s' on %s", selected.Title, time.Now().Format(time.RFC822))
			worktree, err := selected.GetGitWorktree()
			if err != nil {
				return err
			}
			if err = worktree.PushChanges(commitMsg, true); err != nil {
				return err
			}
			return nil
		}

		// Show confirmation modal
		message := fmt.Sprintf("[!] Push changes from session '%s'?", selected.Title)
		return m, m.confirmAction(message, pushAction)
	case keys.KeyCheckout:
		selected := m.list.GetSelectedInstance()
		if selected == nil || selected.Status == session.Loading {
			return m, nil
		}

		// Show help screen before pausing
		m.showHelpScreen(helpTypeInstanceCheckout{}, func() {
			// Pausing kills the tmux session of the instance's name. If another
			// writer has removed or replaced the instance, that session is not its.
			if err := m.storage.CheckHeld(selected); err != nil {
				m.handleError(err)
				return
			}
			if err := selected.Pause(); err != nil {
				m.handleError(err)
			}
			m.tabbedWindow.CleanupTerminalForInstance(selected.Title)
			m.instanceChanged()
		})
		return m, nil
	case keys.KeyMoveUp:
		if m.list.MoveUp() {
			if err := m.storage.SyncInstances(m.list.GetInstances()); err != nil {
				return m, m.handleError(err)
			}
			return m, m.instanceChanged()
		}
		return m, nil
	case keys.KeyMoveDown:
		if m.list.MoveDown() {
			if err := m.storage.SyncInstances(m.list.GetInstances()); err != nil {
				return m, m.handleError(err)
			}
			return m, m.instanceChanged()
		}
		return m, nil
	case keys.KeyResume:
		selected := m.list.GetSelectedInstance()
		if selected == nil || selected.Status == session.Loading {
			return m, nil
		}
		// An entry loaded while it was being created may be running by now.
		wasCreating := selected.Creating()
		if err := m.storage.Refresh(selected); err != nil {
			return m, m.handleError(err)
		}
		if wasCreating && !selected.Paused() {
			return m, tea.Batch(tea.WindowSize(), m.instanceChanged())
		}
		// Resuming attaches to, or starts, the tmux session of the instance's name:
		// not for an instance another writer has removed or replaced.
		if err := m.storage.CheckHeld(selected); err != nil {
			return m, m.handleError(err)
		}
		if err := selected.Resume(); err != nil {
			return m, m.handleError(err)
		}
		return m, tea.WindowSize()
	case keys.KeyEnter:
		if m.list.NumInstances() == 0 {
			return m, nil
		}
		selected := m.list.GetSelectedInstance()
		if selected == nil || selected.Paused() || selected.Status == session.Loading || !selected.TmuxAlive() {
			return m, nil
		}
		// Terminal tab: attach to terminal session
		if m.tabbedWindow.IsInTerminalTab() {
			m.showHelpScreen(helpTypeInstanceAttach{}, func() {
				m.attached = selected
				ch, err := m.tabbedWindow.AttachTerminal()
				if err != nil {
					m.attached = nil
					m.handleError(err)
					return
				}
				<-ch
				m.afterAttach()
				m.instanceChanged()
			})
			return m, nil
		}
		// Show help screen before attaching
		m.showHelpScreen(helpTypeInstanceAttach{}, func() {
			m.attached = selected
			ch, err := m.list.Attach()
			if err != nil {
				m.attached = nil
				m.handleError(err)
				return
			}
			<-ch
			m.afterAttach()
			m.instanceChanged()
		})
		return m, nil
	default:
		return m, nil
	}
}

// afterAttach runs when an attach has returned: the attach sized the sessions to the
// real terminal, so put them back to the sizes of the panes, and show the instance live.
func (m *home) afterAttach() {
	m.state = stateDefault
	m.attached = nil
	// The terminal may have been resized during the attach: ask it, and use the last
	// reported size only when it cannot be asked (as under test).
	if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 && h > 0 {
		m.lastWindowSize = tea.WindowSizeMsg{Width: w, Height: h}
	}
	if m.lastWindowSize.Width > 0 && m.lastWindowSize.Height > 0 {
		m.updateHandleWindowSizeEvent(m.lastWindowSize)
	}
	m.tabbedWindow.ExitPreviewScroll()
}

// instanceChanged updates the preview pane, menu, and diff pane based on the selected instance. It returns an error
// Cmd if there was any error.
func (m *home) instanceChanged() tea.Cmd {
	// selected may be nil
	selected := m.list.GetSelectedInstance()

	m.tabbedWindow.UpdateDiff(selected)
	m.tabbedWindow.SetInstance(selected)
	// Update menu with current instance
	m.menu.SetInstance(selected)

	// If there's no selected instance, we don't need to update the preview.
	if err := m.tabbedWindow.UpdatePreview(selected); err != nil {
		return m.handleError(err)
	}
	if err := m.tabbedWindow.UpdateTerminal(selected); err != nil {
		return m.handleError(err)
	}
	return nil
}

type keyupMsg struct{}

// keydownCallback clears the menu option highlighting after 500ms.
func (m *home) keydownCallback(name keys.KeyName) tea.Cmd {
	m.menu.Keydown(name)
	return func() tea.Msg {
		select {
		case <-m.ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}

		return keyupMsg{}
	}
}

// hideErrMsg implements tea.Msg and clears the error text from the screen.
type hideErrMsg struct{}

// previewTickMsg implements tea.Msg and triggers a preview update
type previewTickMsg struct{}

type instanceChangedMsg struct{}

type instanceStartedMsg struct {
	instance        *session.Instance
	err             error
	promptAfterName bool
	selectedBranch  string
}

// promptNotSentMsg reports that a pending prompt was not sent, so that its
// content can be restored and the user informed.
type promptNotSentMsg struct {
	instance *session.Instance
	prompt   string
	err      error
}

// branchSearchDebounceMsg fires after the debounce interval to trigger a search.
type branchSearchDebounceMsg struct {
	filter  string
	version uint64
}

// branchSearchResultMsg carries search results back to Update.
type branchSearchResultMsg struct {
	branches []string
	version  uint64
}

const branchSearchDebounce = 150 * time.Millisecond

// scheduleBranchSearch returns a debounced tea.Cmd: sleeps, then triggers a search message.
func (m *home) scheduleBranchSearch(filter string, version uint64) tea.Cmd {
	return func() tea.Msg {
		time.Sleep(branchSearchDebounce)
		return branchSearchDebounceMsg{filter: filter, version: version}
	}
}

// runBranchSearch returns a tea.Cmd that performs the git search in the background.
func (m *home) runBranchSearch(filter string, version uint64) tea.Cmd {
	return func() tea.Msg {
		branches, err := git.SearchBranches(m.branchDir(), filter)
		if err != nil {
			log.WarningLog.Printf("branch search failed: %v", err)
			return nil
		}
		return branchSearchResultMsg{branches: branches, version: version}
	}
}

// instanceMetaResult holds the results of a single instance's metadata update,
// computed in a background goroutine.
type instanceMetaResult struct {
	instance  *session.Instance
	updated   bool
	hasPrompt bool
	waiting   bool
	diffStats *git.DiffStats
	// diffed is set when diffStats was computed this tick. Otherwise the instance keeps
	// the counts it has.
	diffed bool
}

// applyPoll sets an instance's observed status from one poll of its pane. A prompt that
// auto-yes answers (hasPrompt) behaves as it always has; an agent waiting for a person
// anywhere else shows as Waiting, and nothing is sent to it.
func applyPoll(r instanceMetaResult) {
	switch {
	case r.waiting && !r.hasPrompt:
		r.instance.SetStatus(session.Waiting)
	case r.updated:
		r.instance.SetStatus(session.Running)
	case r.hasPrompt:
		r.instance.TapEnter()
	default:
		r.instance.SetStatus(session.Ready)
	}
}

// metadataUpdateDoneMsg is sent when the background metadata update completes.
type metadataUpdateDoneMsg struct {
	results  []instanceMetaResult
	selected *session.Instance
}

// instanceStartDoneMsg is sent when the background instance start completes.
type instanceStartDoneMsg struct {
	instance *session.Instance
	err      error
}

// runInstanceStartCmd returns a Cmd that performs the expensive instance.Start(true)
// in a background goroutine so the main event loop stays responsive.
func runInstanceStartCmd(instance *session.Instance) tea.Cmd {
	return func() tea.Msg {
		err := instance.Start(true)
		return instanceStartDoneMsg{instance: instance, err: err}
	}
}

// snapshotActiveInstances returns the currently active (started, not paused)
// instances. Called on the main thread so the filtering doesn't race with
// state mutations.
func (m *home) snapshotActiveInstances() []*session.Instance {
	var out []*session.Instance
	for _, inst := range m.list.GetInstances() {
		if inst.Started() && !inst.Paused() {
			out = append(out, inst)
		}
	}
	return out
}

// tickUpdateMetadataCmd returns a self-chaining Cmd that sleeps 500ms, then polls every
// agent's screen in parallel and runs the git diffs the scheduler orders.
// Because it only re-schedules after completing, overlapping ticks are impossible.
// The active instances slice should be snapshotted on the main thread via
// snapshotActiveInstances() before being passed here.
//
// Every agent's screen is polled every tick. The selected agent gets a full diff every
// tick (the diff pane shows it); the others get a lightweight numstat in turns (see
// diffScheduler), and at most diffMaxConcurrent git diffs run at once. This keeps
// per-instance memory bounded and a tick from starting dozens of git processes together.
func tickUpdateMetadataCmd(sched *diffScheduler, active []*session.Instance, selected *session.Instance) tea.Cmd {
	return func() tea.Msg {
		time.Sleep(500 * time.Millisecond)

		if len(active) == 0 {
			return metadataUpdateDoneMsg{}
		}

		results := make([]instanceMetaResult, len(active))
		var wg sync.WaitGroup
		for idx, inst := range active {
			wg.Add(1)
			go func(i int, instance *session.Instance) {
				defer wg.Done()
				r := &results[i]
				r.instance = instance
				r.updated, r.hasPrompt, r.waiting = instance.Poll()
			}(idx, inst)
		}
		wg.Wait()

		updated := make(map[*session.Instance]bool, len(results))
		for _, r := range results {
			updated[r.instance] = r.updated
		}
		actions := sched.plan(time.Now(), active, selected, updated)

		sem := make(chan struct{}, diffMaxConcurrent)
		for idx := range results {
			act := actions[results[idx].instance]
			if act == diffSkip {
				continue
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(r *instanceMetaResult, act diffAction) {
				defer wg.Done()
				defer func() { <-sem }()
				if act == diffFull {
					r.diffStats = r.instance.ComputeDiff()
				} else {
					r.diffStats = r.instance.ComputeDiffNumstat()
				}
				r.diffed = true
			}(&results[idx], act)
		}
		wg.Wait()

		return metadataUpdateDoneMsg{results: results, selected: selected}
	}
}

// handleError handles all errors which get bubbled up to the app. sets the error message. We return a callback tea.Cmd that returns a hideErrMsg message
// which clears the error message after 3 seconds.
func (m *home) handleError(err error) tea.Cmd {
	log.ErrorLog.Printf("%v", err)
	m.errBox.SetError(err)
	return func() tea.Msg {
		select {
		case <-m.ctx.Done():
		case <-time.After(3 * time.Second):
		}

		return hideErrMsg{}
	}
}

func (m *home) newPromptOverlay() *overlay.TextInputOverlay {
	return overlay.NewTextInputOverlayWithBranchPicker("Enter prompt", "", m.appConfig.GetProfiles())
}

// cancelPromptOverlay cancels the prompt overlay, cleaning up unstarted instances.
func (m *home) cancelPromptOverlay() tea.Cmd {
	selected := m.list.GetSelectedInstance()
	if selected != nil && !selected.Started() {
		m.list.Kill()
	}
	m.textInputOverlay = nil
	m.state = stateDefault
	return tea.Sequence(
		tea.WindowSize(),
		func() tea.Msg {
			m.menu.SetState(ui.StateDefault)
			return nil
		},
	)
}

// reservationKillMessage asks about removing an entry that another process is still
// creating, or stopped creating. It names what that process may have made, because
// none of it is touched and the user may need to check it.
func reservationKillMessage(instance *session.Instance) string {
	return fmt.Sprintf("[!] '%s' is still being created elsewhere, or its creator stopped. "+
		"Remove its list entry only? Nothing is killed or deleted; check afterwards: %s.",
		instance.Title, instance.ReservedNames())
}

// removeReservation removes the stored entry of an instance this process loaded as a
// reservation, and its row. It kills no tmux session and removes no worktree or
// branch: this process made none, and a session of that name may be an orphan the
// creator refused. A creator still at work finds its entry gone and undoes its own.
func (m *home) removeReservation(selected *session.Instance) tea.Cmd {
	return func() tea.Msg {
		// The confirmation discards this result, so the error is shown here.
		if err := m.storage.DeleteReservation(selected.ToInstanceData()); reservationEnded(err) {
			err = m.dropReservationRow(selected)
			m.handleError(err)
			return err
		} else if err != nil {
			m.handleError(err)
			return err
		}
		log.WarningLog.Printf("removed the list entry of %s, which was still being created; left alone: %s",
			selected.Title, selected.ReservedNames())
		// For a reservation, Kill removes the row and nothing else (Instance.Kill).
		// It is this row, whichever one is selected by now.
		m.list.KillInstance(selected)
		return instanceChangedMsg{}
	}
}

// reservationEnded reports whether err says the stored entry of a reservation this
// process loaded is gone, or is another instance's: its creator failed and removed
// it, or someone else did.
func reservationEnded(err error) bool {
	return errors.Is(err, session.ErrInstanceNotFound) || errors.Is(err, session.ErrInstanceReplaced)
}

// dropReservationRow removes the row of such a reservation, which nothing else
// would ever remove: it has no stored entry left to kill or resume. Only the row
// goes (Instance.Kill does nothing for a reservation). It returns what to tell the
// user.
func (m *home) dropReservationRow(selected *session.Instance) error {
	m.list.KillInstance(selected)
	return fmt.Errorf("'%s' was already removed from the list; its row is cleared", selected.Title)
}

// confirmAction shows a confirmation modal and stores the action to execute on confirm
func (m *home) confirmAction(message string, action tea.Cmd) tea.Cmd {
	m.state = stateConfirm

	// Create and show the confirmation overlay using ConfirmationOverlay
	m.confirmationOverlay = overlay.NewConfirmationOverlay(message)
	// Set a fixed width for consistent appearance
	m.confirmationOverlay.SetWidth(50)

	// Set callbacks for confirmation and cancellation
	m.confirmationOverlay.OnConfirm = func() {
		m.state = stateDefault
		// Execute the action if it exists
		if action != nil {
			_ = action()
		}
	}

	m.confirmationOverlay.OnCancel = func() {
		m.state = stateDefault
	}

	return nil
}

func (m *home) View() string {
	listWithPadding := lipgloss.NewStyle().PaddingTop(1).Render(m.list.String())
	previewWithPadding := lipgloss.NewStyle().PaddingTop(1).Render(m.tabbedWindow.String())
	listAndPreview := lipgloss.JoinHorizontal(lipgloss.Top, listWithPadding, previewWithPadding)

	mainView := lipgloss.JoinVertical(
		lipgloss.Center,
		listAndPreview,
		m.menu.String(),
		m.errBox.String(),
	)

	if m.state == statePrompt {
		if m.textInputOverlay == nil {
			log.ErrorLog.Printf("text input overlay is nil")
		}
		return overlay.PlaceOverlay(0, 0, m.textInputOverlay.Render(), mainView, true, true)
	} else if m.state == stateHelp {
		if m.textOverlay == nil {
			log.ErrorLog.Printf("text overlay is nil")
		}
		return overlay.PlaceOverlay(0, 0, m.textOverlay.Render(), mainView, true, true)
	} else if m.state == stateConfirm {
		if m.confirmationOverlay == nil {
			log.ErrorLog.Printf("confirmation overlay is nil")
		}
		return overlay.PlaceOverlay(0, 0, m.confirmationOverlay.Render(), mainView, true, true)
	} else if m.state == stateProject && m.projectPicker != nil {
		return overlay.PlaceOverlay(0, 0, m.projectPicker.Render(), mainView, true, true)
	}

	return mainView
}

// startNewInstance begins naming a new instance created in repo, as "n" does. With prompt ("N") it also
// asks for a prompt after the name, and fetches repo's branches in the background for the branch picker.
func (m *home) startNewInstance(repo string, prompt bool) (tea.Model, tea.Cmd) {
	m.newRepo = repo
	// A new agent has no name yet, so a filter would hide it.
	m.list.ClearFilter()
	var fetchCmd tea.Cmd
	if prompt {
		dir := m.branchDir()
		fetchCmd = func() tea.Msg {
			git.FetchBranches(dir)
			return nil
		}
	}
	instance, err := session.NewInstance(session.InstanceOptions{
		Title:   "",
		Path:    repo,
		Program: m.program,
	})
	if err != nil {
		return m, m.handleError(err)
	}

	m.newInstanceFinalizer = m.list.AddInstance(instance)
	m.list.SetSelectedInstance(m.list.NumInstances() - 1)
	m.state = stateNew
	m.menu.SetState(ui.StateNewInstance)
	if prompt {
		m.promptAfterName = true
	}
	return m, fetchCmd
}

// branchDir is the repository whose branches "N" offers: the chosen project's, or the one the dashboard
// was started in.
func (m *home) branchDir() string {
	if m.newRepo != "" && m.newRepo != "." {
		return m.newRepo
	}
	dir, _ := os.Getwd()
	return dir
}

// handleProjectState runs the project picker opened by "n" or "N".
func (m *home) handleProjectState(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.projectPicker == nil || len(m.pickProjects) == 0 {
		m.projectPicker, m.pickProjects, m.state = nil, nil, stateDefault
		return m, nil
	}
	chosen, cancelled := m.projectPicker.HandleKeyPress(msg)
	if cancelled {
		m.projectPicker, m.pickProjects, m.state = nil, nil, stateDefault
		return m, nil
	}
	if !chosen {
		return m, nil
	}
	p := m.pickProjects[m.projectPicker.Selected()]
	prompt := m.pickPrompt
	m.projectPicker, m.pickProjects, m.state = nil, nil, stateDefault
	if err := m.checkInstanceLimit(); err != nil {
		return m, m.handleError(err)
	}
	return m.startNewInstance(p.repo, prompt)
}
