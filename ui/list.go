package ui

import (
	"claude-squad/log"
	"claude-squad/session"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
)

const readyIcon = "● "
const pausedIcon = "⏸ "
const waitingIcon = "◆ "

// waitingStyle marks an agent that needs a person: its own colour, so it is not mistaken
// for a finished (green) one.
var waitingStyle = lipgloss.NewStyle().
	Foreground(lipgloss.AdaptiveColor{Light: "#d98a00", Dark: "#f5a623"})

var readyStyle = lipgloss.NewStyle().
	Foreground(lipgloss.AdaptiveColor{Light: "#51bd73", Dark: "#51bd73"})

var addedLinesStyle = lipgloss.NewStyle().
	Foreground(lipgloss.AdaptiveColor{Light: "#51bd73", Dark: "#51bd73"})

var removedLinesStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("#de613e"))

var pausedStyle = lipgloss.NewStyle().
	Foreground(lipgloss.AdaptiveColor{Light: "#888888", Dark: "#888888"})

// Each agent takes two rows, the title and the branch, with no blank row around them.
var titleStyle = lipgloss.NewStyle().
	Padding(0, 1).
	Foreground(lipgloss.AdaptiveColor{Light: "#1a1a1a", Dark: "#dddddd"})

var listDescStyle = lipgloss.NewStyle().
	Padding(0, 1).
	Foreground(lipgloss.AdaptiveColor{Light: "#A49FA5", Dark: "#777777"})

var selectedTitleStyle = lipgloss.NewStyle().
	Padding(0, 1).
	Background(lipgloss.Color("#dde4f0")).
	Foreground(lipgloss.AdaptiveColor{Light: "#1a1a1a", Dark: "#1a1a1a"})

var selectedDescStyle = lipgloss.NewStyle().
	Padding(0, 1).
	Background(lipgloss.Color("#dde4f0")).
	Foreground(lipgloss.AdaptiveColor{Light: "#1a1a1a", Dark: "#1a1a1a"})

// moreStyle is the dim "↑ 3 more" / "↓ 5 more" line for the agents scrolled out of view.
var moreStyle = lipgloss.NewStyle().
	Padding(0, 1).
	Foreground(lipgloss.AdaptiveColor{Light: "#A49FA5", Dark: "#777777"})

const (
	// listHeaderRows is what String writes above the first agent: two blank rows, the
	// "Instances" title and a blank row.
	listHeaderRows = 4
	rowsPerItem    = 2
)

var mainTitle = lipgloss.NewStyle().
	Background(lipgloss.Color("62")).
	Foreground(lipgloss.Color("230"))

var autoYesStyle = lipgloss.NewStyle().
	Background(lipgloss.Color("#dde4f0")).
	Foreground(lipgloss.Color("#1a1a1a"))

type List struct {
	items         []*session.Instance
	selectedIdx   int
	height, width int
	// offset is the place of the first agent drawn among the agents that pass the filter
	// (all of them, with none), when they do not all fit.
	offset   int
	renderer *InstanceRenderer
	autoyes  bool

	// filter narrows the list to the agents whose title or branch contains it (see
	// list_filter.go); searching is true while the search box is open.
	filter    string
	searching bool

	// map of repo name to number of instances using it. Used to display the repo name only if there are
	// multiple repos in play.
	repos map[string]int
}

func NewList(spinner *spinner.Model, autoYes bool) *List {
	return &List{
		items:    []*session.Instance{},
		renderer: &InstanceRenderer{spinner: spinner},
		repos:    make(map[string]int),
		autoyes:  autoYes,
	}
}

// SetSize sets the height and width of the list.
func (l *List) SetSize(width, height int) {
	l.width = width
	l.height = height
	l.renderer.setWidth(width)
	l.ensureVisible()
}

// capacity returns how many agents are drawn at once, and whether the list overflows.
// An overflowing list keeps two rows for the "more" lines above and below.
func (l *List) capacity() (n int, overflow bool) {
	rows := l.height - listHeaderRows
	// Only the agents that pass the filter are drawn, so only they take rows.
	shown := l.VisibleCount()
	if l.height <= 0 || shown == 0 || shown*rowsPerItem <= rows {
		return shown, false
	}
	n = (rows - 2) / rowsPerItem
	if n < 1 {
		n = 1
	}
	return n, true
}

// ensureVisible scrolls the list, if it must, so the selected agent is drawn.
func (l *List) ensureVisible() {
	n, overflow := l.capacity()
	if !overflow {
		l.offset = 0
		return
	}
	// The offset and the selection are places among the agents that pass the filter,
	// which are all of them when there is none.
	vis := l.visible()
	pos := 0
	for p, i := range vis {
		if i == l.selectedIdx {
			pos = p
			break
		}
	}
	if pos < l.offset {
		l.offset = pos
	}
	if pos >= l.offset+n {
		l.offset = pos - n + 1
	}
	if maxOffset := len(vis) - n; l.offset > maxOffset {
		l.offset = maxOffset
	}
	if l.offset < 0 {
		l.offset = 0
	}
}

// SetSessionPreviewSize sets the height and width for the tmux sessions. This makes the stdout line have the correct
// width and height.
func (l *List) SetSessionPreviewSize(width, height int) (err error) {
	for i, item := range l.items {
		if !item.Started() || item.Paused() {
			continue
		}

		if innerErr := item.SetPreviewSize(width, height); innerErr != nil {
			err = errors.Join(
				err, fmt.Errorf("could not set preview size for instance %d: %v", i, innerErr))
		}
	}
	return
}

func (l *List) NumInstances() int {
	return len(l.items)
}

// InstanceRenderer handles rendering of session.Instance objects
type InstanceRenderer struct {
	spinner *spinner.Model
	width   int
	// branchPrefix is the configured branch prefix, left off the branch line
	// for display only. Branch names themselves are unchanged.
	branchPrefix string
}

// SetBranchPrefix sets the configured branch prefix, which the list leaves off
// the branch line. Display only: the branches keep their real names.
func (l *List) SetBranchPrefix(prefix string) {
	l.renderer.branchPrefix = prefix
}

// displayBranch is the branch as the list shows it: without the configured prefix,
// unless that would leave nothing.
func displayBranch(branch, prefix string) string {
	if prefix == "" {
		return branch
	}
	if s := strings.TrimPrefix(branch, prefix); s != "" {
		return s
	}
	return branch
}

func (r *InstanceRenderer) setWidth(width int) {
	r.width = AdjustPreviewWidth(width)
}

func (r *InstanceRenderer) Render(i *session.Instance, idx int, selected bool, hasMultipleRepos bool) string {
	prefix := fmt.Sprintf(" %d. ", idx)
	if idx >= 10 {
		prefix = prefix[:len(prefix)-1]
	}
	titleS := selectedTitleStyle
	descS := selectedDescStyle
	if !selected {
		titleS = titleStyle
		descS = listDescStyle
	}

	// add spinner next to title if it's running
	var join string
	switch i.Status {
	case session.Running, session.Loading:
		join = fmt.Sprintf("%s ", r.spinner.View())
	case session.Ready:
		join = readyStyle.Render(readyIcon)
	case session.Waiting:
		join = waitingStyle.Render(waitingIcon)
	case session.Paused:
		join = pausedStyle.Render(pausedIcon)
	default:
	}

	// Cut the title if it's too long
	titleText := i.Title
	widthAvail := r.width - 3 - runewidth.StringWidth(prefix) - 1
	switch {
	case widthAvail <= 0:
		// No room for a title at all in a list this narrow.
		titleText = ""
	case runewidth.StringWidth(titleText) > widthAvail:
		// Truncate counts the ellipsis in the width it is given.
		tail := "..."
		if widthAvail < 3 {
			tail = ""
		}
		titleText = runewidth.Truncate(titleText, widthAvail, tail)
	}
	title := titleS.Render(lipgloss.JoinHorizontal(
		lipgloss.Left,
		lipgloss.Place(r.width-3, 1, lipgloss.Left, lipgloss.Center, fmt.Sprintf("%s %s", prefix, titleText)),
		" ",
		join,
	))

	stat := i.GetDiffStats()

	var diff string
	var addedDiff, removedDiff string
	if stat == nil || stat.Error != nil || stat.IsEmpty() {
		// Don't show diff stats if there's an error or if they don't exist
		addedDiff = ""
		removedDiff = ""
		diff = ""
	} else {
		addedDiff = fmt.Sprintf("+%d", stat.Added)
		removedDiff = fmt.Sprintf("-%d ", stat.Removed)
		diff = lipgloss.JoinHorizontal(
			lipgloss.Center,
			addedLinesStyle.Background(descS.GetBackground()).Render(addedDiff),
			lipgloss.Style{}.Background(descS.GetBackground()).Foreground(descS.GetForeground()).Render(","),
			removedLinesStyle.Background(descS.GetBackground()).Render(removedDiff),
		)
	}

	remainingWidth := r.width
	remainingWidth -= runewidth.StringWidth(prefix)
	remainingWidth -= 1 // for the literal " " in the branchLine format string

	diffWidth := runewidth.StringWidth(addedDiff) + runewidth.StringWidth(removedDiff)
	if diffWidth > 0 {
		diffWidth += 1
	}

	// Use fixed width for diff stats to avoid layout issues
	remainingWidth -= diffWidth

	branch := displayBranch(i.Branch, r.branchPrefix)
	if i.Started() && hasMultipleRepos {
		repoName, err := i.RepoName()
		if err != nil {
			log.ErrorLog.Printf("could not get repo name in instance renderer: %v", err)
		} else {
			branch += fmt.Sprintf(" (%s)", repoName)
		}
	}
	// Don't show branch if there's no space for it. Or show ellipsis if it's too long.
	branchWidth := runewidth.StringWidth(branch)
	if remainingWidth < 0 {
		branch = ""
	} else if remainingWidth < branchWidth {
		if remainingWidth < 3 {
			branch = ""
		} else {
			// Truncate counts the ellipsis in the width it is given.
			branch = runewidth.Truncate(branch, remainingWidth, "...")
		}
	}
	remainingWidth -= runewidth.StringWidth(branch)

	// Add spaces to fill the remaining width.
	spaces := ""
	if remainingWidth > 0 {
		spaces = strings.Repeat(" ", remainingWidth)
	}

	branchLine := fmt.Sprintf("%s %s%s%s", strings.Repeat(" ", len(prefix)), branch, spaces, diff)

	// join title and subtitle
	text := lipgloss.JoinVertical(
		lipgloss.Left,
		title,
		descS.Render(branchLine),
	)

	return text
}

func (l *List) String() string {
	const titleText = " Instances "
	const autoYesText = " auto-yes "

	// Write the title.
	var b strings.Builder
	b.WriteString("\n")
	b.WriteString("\n")

	// Write title line
	// add padding of 2 because the border on list items adds some extra characters
	titleWidth := AdjustPreviewWidth(l.width) + 2
	if !l.autoyes {
		b.WriteString(lipgloss.Place(
			titleWidth, 1, lipgloss.Left, lipgloss.Bottom, mainTitle.Render(titleText)))
	} else {
		title := lipgloss.Place(
			titleWidth/2, 1, lipgloss.Left, lipgloss.Bottom, mainTitle.Render(titleText))
		autoYes := lipgloss.Place(
			titleWidth-(titleWidth/2), 1, lipgloss.Right, lipgloss.Bottom, autoYesStyle.Render(autoYesText))
		b.WriteString(lipgloss.JoinHorizontal(
			lipgloss.Top, title, autoYes))
	}

	b.WriteString("\n")
	// The row under the title: the search box or the filter that is on.
	b.WriteString(l.statusLine(titleWidth))
	b.WriteString("\n")

	// Render the list: the agents that pass the filter (numbered as in the whole list)
	// that fit, around the selected one, and a dim line for each side that has agents out
	// of view. l.offset counts agents that pass the filter.
	l.ensureVisible()
	vis := l.visible()
	n, overflow := l.capacity()
	end := l.offset + n
	if l.filter != "" && len(vis) == 0 {
		b.WriteString(listDescStyle.Render(fmt.Sprintf("No agents match %q", l.filter)))
	}
	if overflow {
		b.WriteString(l.moreLine("↑", l.offset))
		b.WriteString("\n")
	}
	for p := l.offset; p < end && p < len(vis); p++ {
		i := vis[p]
		b.WriteString(l.renderer.Render(l.items[i], i+1, i == l.selectedIdx, len(l.repos) > 1))
		if p != end-1 && p != len(vis)-1 {
			b.WriteString("\n")
		}
	}
	if overflow {
		b.WriteString("\n")
		b.WriteString(l.moreLine("↓", len(vis)-end))
	}
	return lipgloss.Place(l.width, l.height, lipgloss.Left, lipgloss.Top, b.String())
}

// moreLine is the row that says how many agents are out of view on one side; it is
// blank when there are none, so the agents do not move as the list scrolls.
func (l *List) moreLine(arrow string, hidden int) string {
	if hidden <= 0 {
		return ""
	}
	return moreStyle.Render(fmt.Sprintf("%s %d more", arrow, hidden))
}

// Down selects the next item in the list.
func (l *List) Down() {
	if len(l.items) == 0 {
		return
	}
	l.selectedIdx = l.step(1)
}

// Kill kills the selected instance and removes it from the list. It does nothing when
// no agent is selected, which includes a filter that leaves none.
func (l *List) Kill() {
	if l.GetSelectedInstance() == nil {
		return
	}
	l.kill()
}

// kill removes the row at selectedIdx, whether or not the filter draws it.
func (l *List) kill() {
	if len(l.items) == 0 {
		return
	}
	targetInstance := l.items[l.selectedIdx]

	// Whatever is selected afterwards is an agent that is drawn.
	defer l.fixSelection()

	// Kill the tmux session
	if err := targetInstance.Kill(); err != nil {
		log.ErrorLog.Printf("could not kill instance: %v", err)
	}

	// If you delete the last one in the list, select the previous one.
	if l.selectedIdx == len(l.items)-1 {
		defer l.Up()
	}

	// Unregister the reponame.
	repoName, err := targetInstance.RepoName()
	if err != nil {
		log.ErrorLog.Printf("could not get repo name: %v", err)
	} else {
		l.rmRepo(repoName)
	}

	// Since there's items after this, the selectedIdx can stay the same.
	l.items = append(l.items[:l.selectedIdx], l.items[l.selectedIdx+1:]...)
}

// KillInstance kills the given instance and removes its row, whichever row is
// selected: the selection can move between a question about an instance and its
// answer. The selection stays on the row it was on, unless that is the row removed.
func (l *List) KillInstance(target *session.Instance) {
	selected := l.GetSelectedInstance()
	for i, item := range l.items {
		if item == target {
			l.selectedIdx = i
			l.kill()
			if selected != target {
				l.SelectInstance(selected)
			}
			return
		}
	}
}

// RemoveInstance takes the instance out of the list without touching its session,
// worktree or branch: it is for an instance another process has already removed. If it
// was selected, the selection moves to the agent that took its place, or to the one
// before it at the end of the list; otherwise the same agent stays selected. It reports
// whether the instance was in the list.
func (l *List) RemoveInstance(target *session.Instance) bool {
	for i, item := range l.items {
		if item != target {
			continue
		}
		if repoName, err := item.RepoName(); err == nil {
			l.rmRepo(repoName)
		}
		l.items = append(l.items[:i], l.items[i+1:]...)
		switch {
		case i < l.selectedIdx:
			l.selectedIdx--
		case l.selectedIdx >= len(l.items):
			l.selectedIdx = len(l.items) - 1
		}
		if l.selectedIdx < 0 {
			l.selectedIdx = 0
		}
		l.fixSelection() // a drawn agent, if a filter is on
		l.ensureVisible()
		return true
	}
	return false
}

// ReplaceInstance puts replacement in the place of old, keeping its row, the selection
// and the scroll position. It reports whether old was in the list.
func (l *List) ReplaceInstance(old, replacement *session.Instance) bool {
	for i, item := range l.items {
		if item != old {
			continue
		}
		if repoName, err := item.RepoName(); err == nil {
			l.rmRepo(repoName)
		}
		l.items[i] = replacement
		if repoName, err := replacement.RepoName(); err == nil {
			l.addRepo(repoName)
		}
		l.fixSelection() // the replacement may not pass a filter that is on
		return true
	}
	return false
}

func (l *List) Attach() (chan struct{}, error) {
	targetInstance := l.GetSelectedInstance()
	if targetInstance == nil {
		return nil, fmt.Errorf("no agent is selected")
	}
	return targetInstance.Attach()
}

// Up selects the prev item in the list.
func (l *List) Up() {
	if len(l.items) == 0 {
		return
	}
	l.selectedIdx = l.step(-1)
}

func (l *List) addRepo(repo string) {
	if _, ok := l.repos[repo]; !ok {
		l.repos[repo] = 0
	}
	l.repos[repo]++
}

func (l *List) rmRepo(repo string) {
	if _, ok := l.repos[repo]; !ok {
		log.ErrorLog.Printf("repo %s not found", repo)
		return
	}
	l.repos[repo]--
	if l.repos[repo] == 0 {
		delete(l.repos, repo)
	}
}

// AddInstance adds a new instance to the list. It returns a finalizer function that should be called when the instance
// is started. If the instance was restored from storage or is paused, you can call the finalizer immediately.
// When creating a new one and entering the name, you want to call the finalizer once the name is done.
func (l *List) AddInstance(instance *session.Instance) (finalize func()) {
	l.items = append(l.items, instance)
	// The finalizer registers the repo name once the instance is started.
	return func() {
		repoName, err := instance.RepoName()
		if err != nil {
			log.ErrorLog.Printf("could not get repo name: %v", err)
			return
		}

		l.addRepo(repoName)
	}
}

// GetSelectedInstance returns the currently selected instance
func (l *List) GetSelectedInstance() *session.Instance {
	if l.selectedIdx < 0 || l.selectedIdx >= len(l.items) {
		return nil
	}
	// A filter that hides the selected row leaves nothing selected: an action must never
	// reach an agent that is not drawn.
	if !l.matches(l.items[l.selectedIdx]) {
		return nil
	}
	return l.items[l.selectedIdx]
}

// SetSelectedInstance sets the selected index. Noop if the index is out of bounds. An
// agent the filter hides is selected by clearing the filter, so that the selection is
// always drawn.
func (l *List) SetSelectedInstance(idx int) {
	if idx < 0 || idx >= len(l.items) {
		return
	}
	if !l.matches(l.items[idx]) {
		l.ClearFilter()
	}
	l.selectedIdx = idx
}

// SelectInstance finds and selects the given instance in the list.
func (l *List) SelectInstance(target *session.Instance) {
	for i, inst := range l.items {
		if inst == target {
			l.SetSelectedInstance(i)
			return
		}
	}
}

// MoveUp swaps the selected instance with the one above it.
func (l *List) MoveUp() bool {
	return l.move(-1)
}

// MoveDown swaps the selected instance with the one below it.
func (l *List) MoveDown() bool {
	return l.move(1)
}

// move swaps the selected instance with the nearest one that is drawn on that side of
// it: with a filter on, the one it is seen next to.
func (l *List) move(dir int) bool {
	if l.GetSelectedInstance() == nil || len(l.items) < 2 {
		return false
	}
	j := l.neighbour(dir)
	if j < 0 {
		return false
	}
	l.items[l.selectedIdx], l.items[j] = l.items[j], l.items[l.selectedIdx]
	l.selectedIdx = j
	return true
}

// GetInstances returns all instances in the list
func (l *List) GetInstances() []*session.Instance {
	return l.items
}
