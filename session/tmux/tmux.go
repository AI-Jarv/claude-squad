package tmux

import (
	"bytes"
	"claude-squad/cmd"
	"claude-squad/log"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"
)

const ProgramClaude = "claude"

const ProgramAider = "aider"
const ProgramGemini = "gemini"
const ProgramCodex = "codex"

// TmuxSession represents a managed tmux session
type TmuxSession struct {
	// Initialized by NewTmuxSession
	//
	// The name of the tmux session and the sanitized name used for tmux commands.
	sanitizedName string
	program       string
	// ptyFactory is used to create a PTY for the tmux session.
	ptyFactory PtyFactory
	// cmdExec is used to execute commands in the tmux session.
	cmdExec cmd.Executor

	// Initialized by Start or Restore
	//
	// ptmx is a PTY is running the tmux attach command. This can be resized to change the
	// stdout dimensions of the tmux pane. On detach, we close it and set a new one.
	// This should never be nil.
	ptmx *os.File
	// monitor monitors the tmux pane content and sends signals to the UI when it's status changes
	monitor *statusMonitor
	// created is true while a session this process made with new-session has not been
	// killed by it. A failed creation undoes only such a session.
	created bool
	// sessionID is the id new-session printed for the session this process made
	// ("$3"), or "" if it printed none. A name can be taken again by another session;
	// an id is not reused while the server runs, so undoing a creation kills by id only.
	sessionID string
	// serverID names the tmux server that made the session (its pid and start time, as
	// new-session printed them), so that a kill by id is made only on that server.
	serverID string
	// kind is the program kind given by SetKind; "" means decide from program.
	kind string
	// attachCmd is the `tmux attach-session` client running in ptmx, kept so that
	// Release can wait for it.
	attachCmd *exec.Cmd

	// Initialized by Attach
	// Deinitilaized by Detach
	//
	// Channel to be closed at the very end of detaching. Used to signal callers.
	attachCh chan struct{}
	// While attached, we use some goroutines to manage the window size and stdin/stdout. This stuff
	// is used to terminate them on Detach. We don't want them to outlive the attached window.
	ctx    context.Context
	cancel func()
	wg     *sync.WaitGroup
}

const TmuxPrefix = "claudesquad_"

// ErrSessionNotFound is returned when the tmux session backing an instance is gone, which
// happens whenever the tmux server dies (reboot, crash, `tmux kill-server`).
var ErrSessionNotFound = errors.New("tmux session no longer exists")

var whiteSpaceRegex = regexp.MustCompile(`\s+`)

func toClaudeSquadTmuxName(str string) string {
	str = whiteSpaceRegex.ReplaceAllString(str, "")
	str = strings.ReplaceAll(str, ".", "_") // tmux replaces all . with _
	return fmt.Sprintf("%s%s", TmuxPrefix, str)
}

// SessionName returns the name tmux gives the session for an instance title, for
// telling whether two titles would share a session. Titles that differ only in
// whitespace, or in ".", ":" and "_", map to the same name: tmux itself replaces
// both "." and ":" in a session name with "_".
func SessionName(title string) string {
	return strings.ReplaceAll(toClaudeSquadTmuxName(title), ":", "_")
}

// NewTmuxSession creates a new TmuxSession with the given name and program.
func NewTmuxSession(name string, program string) *TmuxSession {
	return newTmuxSession(name, program, MakePtyFactory(), cmd.MakeExecutor())
}

// NewTmuxSessionWithDeps creates a new TmuxSession with provided dependencies for testing.
func NewTmuxSessionWithDeps(name string, program string, ptyFactory PtyFactory, cmdExec cmd.Executor) *TmuxSession {
	return newTmuxSession(name, program, ptyFactory, cmdExec)
}

func newTmuxSession(name string, program string, ptyFactory PtyFactory, cmdExec cmd.Executor) *TmuxSession {
	return &TmuxSession{
		sanitizedName: SessionName(name),
		program:       program,
		ptyFactory:    ptyFactory,
		cmdExec:       cmdExec,
	}
}

// Start creates and starts a new tmux session, then attaches to it. Program is the command to run in
// the session (ex. claude). workdir is the git worktree directory.
func (t *TmuxSession) Start(workDir string) error {
	return t.start(workDir, t.program)
}

// StartContinue starts a new session like Start, but asks the program to pick up its most
// recent conversation in workDir (see continueCommand). Used when resuming a paused instance.
func (t *TmuxSession) StartContinue(workDir string) error {
	return t.start(workDir, continueCommand(t.program))
}

// continueCommand returns the shell command that resumes program's most recent conversation
// in the current directory. For claude that is `claude --continue`, falling back to a fresh
// `claude` when there is no conversation to continue (tmux runs the command via the shell).
// Programs without a known continue flag are returned unchanged.
func continueCommand(program string) string {
	if filepath.Base(programWord(program)) != ProgramClaude {
		return program
	}
	return program + " --continue || " + program
}

// programWord returns the executable a program string runs, looking past a leading `env`
// and leading NAME=value assignments, so `env CLAUDE_CONFIG_DIR=/x claude` and
// `FOO=1 claude` are both recognized as claude. It returns "" for an empty program.
func programWord(program string) string {
	fields := strings.Fields(program)
	for i, f := range fields {
		if i == 0 && f == "env" {
			continue
		}
		if eq := strings.IndexByte(f, '='); eq > 0 && !strings.ContainsAny(f[:eq], "/\"'") {
			continue
		}
		return f
	}
	return ""
}

// exactTarget names the session as a tmux target that matches this session only. A
// plain name also matches any session it is a prefix of, so a command aimed at a
// session that is gone would land on a neighbour. Commands that take a pane target
// (capture-pane, set-option) need the trailing colon as well, exactTarget() + ":":
// without it tmux reads the whole string, "=" included, as a pane name.
func (t *TmuxSession) exactTarget() string {
	return "=" + t.sanitizedName
}

// Created reports whether this process made the session and has not killed it.
func (t *TmuxSession) Created() bool {
	return t.created
}

var sessionIDRegex = regexp.MustCompile(`^\$[0-9]+$`)

// serverIDFormat names the tmux server: its pid and start time.
const serverIDFormat = "#{pid} #{start_time}"

// sessionIDFormat makes new-session print the id of the session it made and the
// server it made it on.
const sessionIDFormat = "#{session_id} " + serverIDFormat

// CloseCreated undoes a creation: it lets go of the session and kills it only if this
// process made it, and only by the id tmux gave it then. It never kills by name: by
// the time a creation is undone the name may belong to another session, made after
// ours was killed by someone else. With no id it kills nothing and says so.
func (t *TmuxSession) CloseCreated() error {
	_ = t.Release()
	if !t.created {
		return nil
	}
	if t.sessionID == "" {
		return fmt.Errorf("tmux session %s: not killed, because its id is not known; it may still be running", t.sanitizedName)
	}
	if t.serverID == "" {
		return fmt.Errorf("tmux session %s (id %s): not killed, because the tmux server that made it is not known; it may still be running", t.sanitizedName, t.sessionID)
	}
	// An id is not reused while a server runs, but a server that restarted counts
	// from $0 again. Kill the id only on the server that made it.
	out, err := t.cmdExec.Output(exec.Command("tmux", "display-message", "-p", "-t", t.sessionID, serverIDFormat))
	switch {
	case err != nil:
		// No such id here: the session is gone, and so is nothing of ours.
	case strings.TrimSpace(string(out)) != t.serverID:
		log.WarningLog.Printf("tmux server of session %s (id %s) is not the one that made it (%q, now %q): not killed",
			t.sanitizedName, t.sessionID, t.serverID, strings.TrimSpace(string(out)))
		t.created = false
		return nil
	}
	if err := t.cmdExec.Run(exec.Command("tmux", "kill-session", "-t", t.sessionID)); err != nil {
		// A session that is already gone (its program exited, or another writer
		// killed it) cannot be killed, and is not left behind.
		if t.cmdExec.Run(exec.Command("tmux", "has-session", "-t", t.sessionID)) == nil {
			return fmt.Errorf("tmux session %s (id %s): %w", t.sanitizedName, t.sessionID, err)
		}
	}
	t.created = false
	return nil
}

// fallbackTerm is the terminal type given to a tmux client that runs under a pty when
// the environment has none that works.
const fallbackTerm = "xterm-256color"

// withUsableTerm makes a tmux client that runs under a pty start where TERM is unset,
// "unknown" or "dumb", as under a supervisor started by the system: such a client
// stops with "missing or unsuitable terminal". The pty is ours and tmux's own output
// to it is never shown, so any known type will do. It does not change what TERM the
// program in the session sees: the session sets that itself (default-terminal).
func withUsableTerm(c *exec.Cmd) *exec.Cmd {
	switch os.Getenv("TERM") {
	case "", "unknown", "dumb":
		env := c.Env
		if env == nil {
			env = os.Environ()
		}
		kept := make([]string, 0, len(env)+1)
		for _, kv := range env {
			if !strings.HasPrefix(kv, "TERM=") {
				kept = append(kept, kv)
			}
		}
		c.Env = append(kept, "TERM="+fallbackTerm)
	}
	return c
}

func (t *TmuxSession) start(workDir string, command string) error {
	// Check if the session already exists
	if t.DoesSessionExist() {
		return fmt.Errorf("tmux session already exists: %s", t.sanitizedName)
	}

	// Create a new detached tmux session and start the program in it. new-session
	// prints the id of the session it made (-P -F): asking for the id by name
	// afterwards would give the id of whichever session then holds the name.
	cmd := withUsableTerm(exec.Command("tmux", "new-session", "-d", "-s", t.sanitizedName, "-c", workDir, "-P", "-F", sessionIDFormat, command))
	// The pty factory leaves a stream that is already set, so this is read through
	// a pipe that Wait drains, not from the pty.
	var printed bytes.Buffer
	cmd.Stdout = &printed
	// What tmux says when it refuses is on standard error: keep it for the error.
	var refusal bytes.Buffer
	cmd.Stderr = &refusal

	ptmx, err := t.ptyFactory.Start(cmd)
	if err != nil {
		// tmux never ran, so a session of this name is not ours: it is not killed.
		return fmt.Errorf("error starting tmux session: %w", err)
	}
	// The pty new-session ran in is of no use after it, on any return.
	defer ptmx.Close()
	// new-session exits non-zero when it made no session, as when another creator
	// took the name after the check above. Stop here: the session of this name is
	// then not ours to configure, attach to or kill. (A test factory does not start
	// the command, and there is nothing to wait for.)
	if cmd.Process != nil {
		if waitErr := cmd.Wait(); waitErr != nil {
			if msg := strings.TrimSpace(refusal.String()); msg != "" {
				waitErr = fmt.Errorf("%w: %s", waitErr, msg)
			}
			return fmt.Errorf("error starting tmux session %s: %w", t.sanitizedName, waitErr)
		}
	}
	// With the id, the wait below is for this session and no other. Without it the
	// name is all there is to wait for, and the undo kills nothing (CloseCreated).
	id, server, _ := strings.Cut(strings.TrimSpace(printed.String()), " ")
	server = strings.TrimSpace(server)
	exists := t.DoesSessionExist
	if sessionIDRegex.MatchString(id) {
		exists = func() bool {
			return t.cmdExec.Run(exec.Command("tmux", "has-session", "-t", id)) == nil
		}
	} else {
		log.WarningLog.Printf("tmux did not print the id of new session %s (got %q)", t.sanitizedName, id)
		id = ""
	}

	// Poll for session existence with exponential backoff
	timeout := time.After(2 * time.Second)
	sleepDuration := 5 * time.Millisecond
	for !exists() {
		select {
		case <-timeout:
			// The session was not seen, so there is nothing to kill: with an id it
			// is gone, and without one a session that turns up under the name later
			// may be someone else's.
			return fmt.Errorf("timed out waiting for tmux session %s (nothing was killed: if it appears later, it is left running)", t.sanitizedName)
		default:
			time.Sleep(sleepDuration)
			// Exponential backoff up to 50ms max
			if sleepDuration < 50*time.Millisecond {
				sleepDuration *= 2
			}
		}
	}
	t.created = true
	t.sessionID = id
	t.serverID = server

	// Set history limit to enable scrollback (default is 2000, we'll use 10000 for more history)
	historyCmd := exec.Command("tmux", "set-option", "-t", t.exactTarget()+":", "history-limit", "10000")
	if err := t.cmdExec.Run(historyCmd); err != nil {
		log.InfoLog.Printf("Warning: failed to set history-limit for session %s: %v", t.sanitizedName, err)
	}

	// Enable mouse scrolling for the session
	mouseCmd := exec.Command("tmux", "set-option", "-t", t.exactTarget()+":", "mouse", "on")
	if err := t.cmdExec.Run(mouseCmd); err != nil {
		log.InfoLog.Printf("Warning: failed to enable mouse scrolling for session %s: %v", t.sanitizedName, err)
	}

	err = t.Restore()
	if err != nil {
		if cleanupErr := t.CloseCreated(); cleanupErr != nil {
			err = fmt.Errorf("%v (cleanup error: %v)", err, cleanupErr)
		}
		return fmt.Errorf("error restoring tmux session: %w", err)
	}

	return nil
}

// CheckAndHandleTrustPrompt checks the pane content once for a trust prompt and dismisses it if found.
// Returns true if the prompt was found and handled.
func (t *TmuxSession) CheckAndHandleTrustPrompt() bool {
	content, err := t.CapturePaneContent()
	if err != nil {
		return false
	}

	if strings.HasSuffix(t.program, ProgramClaude) {
		if strings.Contains(content, "Do you trust the files in this folder?") ||
			strings.Contains(content, "new MCP server") {
			if err := t.TapEnter(); err != nil {
				log.ErrorLog.Printf("could not tap enter on trust/MCP screen: %v", err)
			}
			return true
		}
	} else {
		if strings.Contains(content, "Open documentation url for more info") {
			if err := t.TapDAndEnter(); err != nil {
				log.ErrorLog.Printf("could not tap enter on trust screen: %v", err)
			}
			return true
		}
	}
	return false
}

// IsCliReady checks if the CLI program in the tmux session has finished
// initializing and is ready to accept user input.
func (t *TmuxSession) IsCliReady() bool {
	content, err := t.CapturePaneContent()
	return err == nil && t.hasReadyPrompt(content)
}

// hasReadyPrompt reports whether a pane snapshot shows the ready prompt of the
// configured program. It only inspects content: deciding how long a snapshot must
// stay put before it can be trusted is WaitForCliReady's job.
func (t *TmuxSession) hasReadyPrompt(content string) bool {
	trimmed := strings.TrimRight(content, " \t\n\r")

	switch t.programKind() {
	case ProgramClaude:
		return claudeReady(content)
	case ProgramAider, ProgramGemini, ProgramCodex:
		return strings.HasSuffix(trimmed, ">")
	default:
		// Unknown CLI: no specific check, rely on stability fallback in WaitForCliReady
		return false
	}
}

// SetKind tells the session which program it runs ("claude", "aider", "gemini" or
// "codex") when the program string does not say, as with a launcher script that execs
// the agent. "" goes back to deciding from the program string.
func (t *TmuxSession) SetKind(kind string) {
	t.kind = kind
}

func isKnownKind(kind string) bool {
	switch kind {
	case ProgramClaude, ProgramAider, ProgramGemini, ProgramCodex:
		return true
	}
	return false
}

// wrappers are programs that run the next non-flag word as a program, and so do not
// hide what it is.
var wrappers = map[string]bool{"env": true, "npx": true, "caffeinate": true, "nice": true, "exec": true}

func isAssignment(word string) bool {
	eq := strings.IndexByte(word, '=')
	return eq > 0 && !strings.ContainsAny(word[:eq], "/\"'")
}

func isNumber(word string) bool {
	return word != "" && strings.Trim(word, "0123456789") == ""
}

// KindOf is the kind of agent a program string runs, or "" if unknown. A kind given
// explicitly (the launcher's, say) wins if it is a known kind. Otherwise it is read
// from the executable word alone, after leading NAME=value assignments, and after a
// wrapper from the list above (env, npx, caffeinate, nice, exec) with its flags: so
// `claude --model x`, `/usr/bin/claude`, `env X=1 gemini`, `npx claude` and
// `caffeinate -i claude` are recognized. An argument is never looked at: `llm chat -m
// claude`, `agent --provider claude` and `cd /work/claude && agent` are unknown, as is
// a launcher such as `pool-agent lane` or `my-claude-wrapper`. (A flag's value after a
// wrapper is skipped only if it is a number, as in `nice -n 10 claude`.)
func KindOf(program, explicit string) string {
	if explicit != "" {
		if isKnownKind(explicit) {
			return explicit
		}
		return ""
	}
	fields := strings.Fields(program)
	for i := 0; i < len(fields); i++ {
		word := fields[i]
		if isAssignment(word) {
			continue
		}
		base := filepath.Base(word)
		if isKnownKind(base) {
			return base
		}
		if !wrappers[base] {
			return ""
		}
		// The wrapper's own flags (and numeric values of them) and assignments, then
		// the program it runs.
		for i+1 < len(fields) {
			next := fields[i+1]
			if strings.HasPrefix(next, "-") || isAssignment(next) || (isNumber(next) && strings.HasPrefix(fields[i], "-")) {
				i++
				continue
			}
			break
		}
	}
	return ""
}

// programKind is the kind of program the session runs (see KindOf), as told by SetKind
// or read from the program.
func (t *TmuxSession) programKind() string { return KindOf(t.program, t.kind) }

// cliHasReadyDetection reports whether WaitReady insists on a ready screen. Only
// Claude's is exact (see claudeReady). The `>` tests of the other kinds are not known
// to match their real screens, so for them a screen that has settled is ready whether
// or not it ends in `>`, as for an unknown program.
func (t *TmuxSession) cliHasReadyDetection() bool {
	return t.programKind() == ProgramClaude
}

// WaitForCliReady polls until the CLI is ready for input or the timeout expires.
// A known CLI must show its ready prompt and the pane must then stay unchanged for
// a full second. Claude Code with SessionStart hooks paints its prompt glyph while
// the hooks are still writing, and submitting a prompt during that window loses the
// Enter keystroke. CLIs without a known ready pattern fall back to content
// stability alone.
// Returns true if the CLI became ready, false on timeout.
func (t *TmuxSession) WaitForCliReady(timeout time.Duration) bool {
	return t.WaitReady(timeout) == Ready
}

// ReadyState is the outcome of WaitReady.
type ReadyState int

const (
	// Ready: the program is ready for input.
	Ready ReadyState = iota
	// NotReady: the timeout passed and the session is still there.
	NotReady
	// SessionGone: the session ended while waiting, as when the program exited.
	SessionGone
)

var (
	yesNoQuestion = regexp.MustCompile(`(?i)\(y(es)?/n(o)?\)|\[y(es)?/n(o)?\]|\(y\)es/\(n\)o|\byes/no\b`)
	numberedLine  = regexp.MustCompile(`^[\s\x{00A0}]*[❯›>*]?[\s\x{00A0}]*\d+[.)]\s+\S`)
)

// showsChoicePrompt reports whether a screen (ANSI stripped) asks a yes/no question or
// lists numbered options: the shape of a start-up dialog (aider's `(Y)es/(N)o`, a
// trust or login selector) as opposed to an input prompt.
func showsChoicePrompt(screen string) bool {
	if yesNoQuestion.MatchString(screen) {
		return true
	}
	numbered := 0
	for _, line := range strings.Split(screen, "\n") {
		if numberedLine.MatchString(line) {
			numbered++
		}
	}
	return numbered >= 2
}

// notReady is the outcome of a wait that ran out of time: one last look at whether the
// session is still there, so that a program that ended during the final poll is not
// reported as one that was merely slow.
func (t *TmuxSession) notReady() ReadyState {
	if !t.DoesSessionExist() {
		return SessionGone
	}
	return NotReady
}

// WaitReady is WaitForCliReady that tells a timeout from a session that has ended.
func (t *TmuxSession) WaitReady(timeout time.Duration) ReadyState {
	if timeout <= 0 {
		return NotReady
	}
	guarded := false

	const (
		interval     = 200 * time.Millisecond
		settleWindow = time.Second
	)

	known := t.cliHasReadyDetection()
	// aider, gemini and codex have no exact ready screen here, but a settled screen
	// that asks a question or offers numbered options is a start-up dialog, not an
	// input box.
	switch t.programKind() {
	case ProgramAider, ProgramGemini, ProgramCodex:
		guarded = true
	}
	deadline := time.Now().Add(timeout)
	var (
		prevContent string
		stableSince time.Time
	)

	for {
		if !time.Now().Before(deadline) {
			log.InfoLog.Printf("WaitForCliReady: timed out after %v for %s", timeout, t.program)
			return t.notReady()
		}

		content, err := t.CapturePaneContent()
		if err != nil && !t.DoesSessionExist() {
			log.InfoLog.Printf("WaitForCliReady: session %s ended while waiting", t.sanitizedName)
			return SessionGone
		}
		if err != nil || strings.TrimSpace(content) == "" || (known && !t.hasReadyPrompt(content)) ||
			(guarded && showsChoicePrompt(stripANSI(content))) {
			// A failed, blank, or prompt-less capture is not a settled input surface.
			prevContent, stableSince = "", time.Time{}
		} else if content != prevContent {
			// New output restarts the stability window.
			prevContent, stableSince = content, time.Now()
		}

		if !stableSince.IsZero() && time.Since(stableSince) >= settleWindow {
			if time.Now().Before(deadline) {
				if !known {
					log.InfoLog.Printf("WaitForCliReady: content stable for %v, assuming ready", settleWindow)
				}
				return Ready
			}
			log.InfoLog.Printf("WaitForCliReady: timed out after %v for %s", timeout, t.program)
			return t.notReady()
		}

		sleep := interval
		if remaining := time.Until(deadline); remaining < sleep {
			sleep = remaining
		}
		if sleep > 0 {
			time.Sleep(sleep)
		}
	}
}

// normalizePrompt makes line ends LF and drops the trailing ones, so that the text is
// pasted as it reads and is submitted by the one Enter after it.
func normalizePrompt(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.TrimRight(text, "\n")
}

// runWithMessage runs a tmux command and, if it fails, returns an error that carries
// what tmux printed on standard error. (Executor.Run drops it.)
func (t *TmuxSession) runWithMessage(c *exec.Cmd) error {
	_, err := t.cmdExec.Output(c)
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err
}

// Timings of SubmitPrompt.
var (
	// pasteSettle is how long the program gets to take in the pasted text before Enter
	// (see Instance.SendPrompt: Claude Code drops an Enter that arrives too early).
	pasteSettle = 500 * time.Millisecond
	// pasteSettleMax bounds that wait, for a screen that never stops changing.
	pasteSettleMax = 5 * time.Second
	// submitConfirmWait is how long the submission has to show after Enter.
	submitConfirmWait = 3 * time.Second
)

// SubmitPrompt delivers text as one paste (tmux load-buffer, then paste-buffer -p,
// which is a bracketed paste when the program asked for one), waits for the screen to
// settle, presses Enter once, and looks for the submission. It returns nil only when
// it saw it. For Claude that is something only a submission produces: the input box no
// longer holds the text, or "esc to interrupt" appears; confirmed is then true. For any
// other kind it is a change of the screen, which any output would cause, and confirmed
// is false: the caller should say so. An error after the paste means the text may be in
// the input box.
func (t *TmuxSession) SubmitPrompt(text string) (confirmed bool, err error) {
	text = normalizePrompt(text)
	if strings.TrimSpace(text) == "" {
		return false, errors.New("prompt is empty")
	}
	buffer := fmt.Sprintf("%s-%d-%d", t.sanitizedName, os.Getpid(), time.Now().UnixNano())

	load := exec.Command("tmux", "load-buffer", "-b", buffer, "-")
	load.Stdin = strings.NewReader(text)
	if err := t.runWithMessage(load); err != nil {
		return false, fmt.Errorf("error loading the prompt into a tmux buffer (nothing was pasted): %w", err)
	}
	// -d removes the buffer once pasted; if the paste fails, remove it here.
	paste := exec.Command("tmux", "paste-buffer", "-p", "-d", "-b", buffer, "-t", t.exactTarget()+":")
	if err := t.runWithMessage(paste); err != nil {
		_ = t.cmdExec.Run(exec.Command("tmux", "delete-buffer", "-b", buffer))
		return false, fmt.Errorf("error pasting the prompt: %w", err)
	}

	// Let the program take the paste in: the screen must stop changing (for at least
	// pasteSettle, at most pasteSettleMax) before it is taken as the baseline and Enter
	// is pressed. Claude Code drops an Enter that arrives while it is still drawing.
	pasted, settled, err := t.settledScreen()
	if err != nil {
		return false, fmt.Errorf("prompt pasted, but the screen could not be read: %w", err)
	}
	claude := t.programKind() == ProgramClaude
	if !settled && !claude {
		// A change of the screen is the only evidence there will be, and a screen that
		// never stops changing makes any change worthless as evidence. Enter is not pressed.
		return false, fmt.Errorf("prompt pasted, but the screen did not settle within %v, so a submission could not be told from other output; Enter was not pressed", pasteSettleMax)
	}
	if !claude {
		// The change has to come after Enter: the baseline is a capture taken now.
		fresh, err := t.CapturePaneContent()
		if err != nil {
			return false, fmt.Errorf("prompt pasted, but the screen could not be read: %w", err)
		}
		pasted = fresh
	}
	pastedScreen := stripANSI(pasted)
	snippet := promptSnippet(text)
	// For Claude, the submission is read from the input box, which needs the pasted
	// text to have been seen in it first.
	seenInBox := false
	if claude {
		seenInBox, _ = claudeBoxHolds(pastedScreen, snippet)
	}
	wasBusy := claudeBusy(pastedScreen)

	if err := t.runWithMessage(exec.Command("tmux", "send-keys", "-t", t.exactTarget()+":", "Enter")); err != nil {
		return false, fmt.Errorf("prompt pasted, but Enter could not be sent: %w", err)
	}

	deadline := time.Now().Add(submitConfirmWait)
	for {
		content, err := t.CapturePaneContent()
		if err == nil {
			if claude {
				screen := stripANSI(content)
				holds, boxFound := claudeBoxHolds(screen, snippet)
				// Only submission produces these: the box no longer holds the text
				// that was in it, or the program says it is working (when it was not
				// before).
				if (seenInBox && boxFound && !holds) || (!wasBusy && claudeBusy(screen)) {
					return true, nil
				}
			} else if content != pasted {
				// Any change at all: weaker, and the caller is told so.
				return false, nil
			}
		}
		if !time.Now().Before(deadline) {
			if claude {
				return false, errors.New("prompt pasted and Enter sent, but the input box still holds it and the agent does not say it is working: it is not known that the agent took it")
			}
			return false, errors.New("prompt pasted and Enter sent, but the screen did not change: it is not known that the agent took it")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// settledScreen waits until the pane has not changed for pasteSettle, and returns it
// with settled true; after pasteSettleMax it returns the latest screen with settled
// false.
func (t *TmuxSession) settledScreen() (content string, settled bool, err error) {
	deadline := time.Now().Add(pasteSettleMax)
	var (
		prev  string
		since time.Time
	)
	for {
		content, err := t.CapturePaneContent()
		if err != nil {
			return "", false, err
		}
		if since.IsZero() || content != prev {
			prev, since = content, time.Now()
		}
		if time.Since(since) >= pasteSettle {
			return content, true, nil
		}
		if !time.Now().Before(deadline) {
			return content, false, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Restore attaches to an existing session and restores the window size
func (t *TmuxSession) Restore() error {
	// attach-session against a missing session still forks a process successfully, so the
	// PTY start below would report no error while leaving us attached to nothing. Check
	// first so callers can tell "session is gone" apart from "PTY failed".
	if !t.DoesSessionExist() {
		return ErrSessionNotFound
	}

	attachCmd := withUsableTerm(exec.Command("tmux", "attach-session", "-t", t.exactTarget()))
	ptmx, err := t.ptyFactory.Start(attachCmd)
	if err != nil {
		return fmt.Errorf("error opening PTY: %w", err)
	}
	t.ptmx = ptmx
	t.attachCmd = attachCmd
	t.monitor = newStatusMonitor()
	return nil
}

type statusMonitor struct {
	// Store hashes to save memory.
	prevOutputHash []byte
}

func newStatusMonitor() *statusMonitor {
	return &statusMonitor{}
}

// hash hashes the string.
func (m *statusMonitor) hash(s string) []byte {
	h := sha256.New()
	// TODO: this allocation sucks since the string is probably large. Ideally, we hash the string directly.
	h.Write([]byte(s))
	return h.Sum(nil)
}

// TapEnter sends an enter keystroke to the tmux pane.
func (t *TmuxSession) TapEnter() error {
	_, err := t.ptmx.Write([]byte{0x0D})
	if err != nil {
		return fmt.Errorf("error sending enter keystroke to PTY: %w", err)
	}
	return nil
}

// TapDAndEnter sends 'D' followed by an enter keystroke to the tmux pane.
func (t *TmuxSession) TapDAndEnter() error {
	_, err := t.ptmx.Write([]byte{0x44, 0x0D})
	if err != nil {
		return fmt.Errorf("error sending enter keystroke to PTY: %w", err)
	}
	return nil
}

func (t *TmuxSession) SendKeys(keys string) error {
	_, err := t.ptmx.Write([]byte(keys))
	return err
}

// HasUpdated checks if the tmux pane content has changed since the last tick. It also returns true if
// the tmux pane has a prompt for aider or claude code.
func (t *TmuxSession) HasUpdated() (updated bool, hasPrompt bool) {
	updated, hasPrompt, _ = t.Poll()
	return updated, hasPrompt
}

// Poll is HasUpdated plus waiting: whether the pane shows an agent waiting for a person
// to answer, whatever program was started. waiting never triggers auto-yes; hasPrompt
// does, as before.
func (t *TmuxSession) Poll() (updated bool, hasPrompt bool, waiting bool) {
	content, err := t.CapturePaneContent()
	if err != nil {
		log.ErrorLog.Printf("error capturing pane content in status monitor: %v", err)
		return false, false, false
	}
	waiting = HasWaitingPrompt(content)

	hasPrompt = t.hasAutoYesPrompt(content)

	if !bytes.Equal(t.monitor.hash(content), t.monitor.prevOutputHash) {
		t.monitor.prevOutputHash = t.monitor.hash(content)
		return true, hasPrompt, waiting
	}
	return false, hasPrompt, waiting
}

// hasAutoYesPrompt reports whether the pane shows a prompt that auto-yes answers. Only
// claude, aider and gemini started directly are recognised.
func (t *TmuxSession) hasAutoYesPrompt(content string) bool {
	if t.program == ProgramClaude {
		return strings.Contains(content, "No, and tell Claude what to do differently")
	} else if strings.HasPrefix(t.program, ProgramAider) {
		return strings.Contains(content, "(Y)es/(N)o/(D)on't ask again")
	} else if strings.HasPrefix(t.program, ProgramGemini) {
		return strings.Contains(content, "Yes, allow once")
	}
	return false
}

// detachSeq matches a detach keypress anywhere in one read from the terminal. Agents such as Codex and Gemini switch
// the terminal to extended key reporting, where a press can arrive with its event type (":1") and bundled with other
// reports in the same read, so an exact match on the whole read missed it. Matched: Shift-Left (xterm/kitty, rxvt)
// and Ctrl-q (CSI u, modifyOtherKeys). Release (":3") and repeat (":2") events are not matched.
// Shift-Left also comes as SS3 (ESC O 2 D, ESC O 1;2 D) once an agent sets application cursor keys, as Codex and
// Gemini do (seen 2026-12-10).
var detachSeq = regexp.MustCompile(`\x1b\[(?:1;2(?::1)?D|d|113;5(?::1)?u|27;5;113~)|\x1bO(?:1;)?2D`)

// IsDetachKey reports whether one read from the terminal contains a detach keypress. The plain Ctrl-q byte counts
// only when it is (nearly) the whole read, so that a paste containing 0x11 does not detach.
func IsDetachKey(in []byte) bool {
	if len(in) <= 2 && bytes.IndexByte(in, 17) >= 0 {
		return true
	}
	return detachSeq.Match(in)
}

func (t *TmuxSession) Attach() (chan struct{}, error) {
	t.attachCh = make(chan struct{})

	t.wg = &sync.WaitGroup{}
	t.wg.Add(1)
	t.ctx, t.cancel = context.WithCancel(context.Background())

	// The first goroutine should terminate when the ptmx is closed. We use the
	// waitgroup to wait for it to finish.
	// The 2nd one returns when you press escape to Detach. It doesn't need to be
	// in the waitgroup because is the goroutine doing the Detaching; it waits for
	// all the other ones.
	ctx, ptmx := t.ctx, t.ptmx
	go func() {
		defer t.wg.Done()
		// Not io.Copy: a read already waiting on the pty does not end when Detach closes it (the pty is in
		// blocking mode once its size has been set), only when the agent prints. Detach makes tmux redraw,
		// and this loop stops at the first read after the detach, without printing it.
		buf := make([]byte, 32*1024)
		for {
			n, err := ptmx.Read(buf)
			if ctx.Err() != nil {
				return
			}
			if n > 0 {
				_, _ = os.Stdout.Write(buf[:n])
			}
			if err != nil {
				break
			}
		}
		// When the copy ends, it means the connection was closed
		// This could be due to normal detach or Ctrl-D
		// Check if the context is done to determine if it was a normal detach
		select {
		case <-t.ctx.Done():
			// Normal detach, do nothing
		default:
			// If context is not done, it was likely an abnormal termination (Ctrl-D)
			// Print warning message
			fmt.Fprintf(os.Stderr, "\n\033[31mError: Session terminated without detaching. Use Ctrl-Q to properly detach from tmux sessions.\033[0m\n")
		}
	}()

	go func() {
		// Close the channel after 50ms
		timeoutCh := make(chan struct{})
		go func() {
			time.Sleep(50 * time.Millisecond)
			close(timeoutCh)
		}()

		// Read input from stdin and check for Ctrl+q
		attachedAt := time.Now()
		var replies replyScanner
		var strs stringFilter
		buf := make([]byte, 1024)
		gate := newKeyGate(backtickWindow, func(b []byte) {
			if p := t.ptmx; p != nil {
				_, _ = p.Write(b)
			}
		})
		for {
			nr, err := os.Stdin.Read(buf)
			if err != nil {
				if err == io.EOF {
					gate.Stop()
					break
				}
				continue
			}

			// Nuke the first bytes of stdin, up to 64, to prevent tmux from reading it.
			// When we attach, there tends to be terminal control sequences like ?[?62c0;95;0c or
			// ]10;rgb:f8f8f8. The control sequences depend on the terminal (warp vs iterm). We should use regex ideally
			// but this works well for now. Log this for debugging.
			//
			// There seems to always be control characters, but I think it's possible for there not to be. The heuristic
			// here can be: if there's characters within 50ms, then assume they are control characters and nuke them.
			select {
			case <-timeoutCh:
			default:
				log.InfoLog.Printf("nuked first stdin: %q", buf[:nr])
				replies.feed(buf[:nr])
				continue
			}

			in := buf[:nr]
			if replies.mid() { // the drop above cut a terminal reply: drop the rest of it too
				n := replies.finish(in)
				log.InfoLog.Printf("dropped rest of a cut terminal reply: %q", in[:n])
				in = in[n:]
			}
			if early := time.Since(attachedAt) < replyWindow; early || strs.active() {
				s := strs.filter(in, early)
				if early {
					s = stripDA(s)
				}
				if len(s) != len(in) {
					log.InfoLog.Printf("dropped terminal replies from %d bytes, %d left", len(in), len(s))
					in = s
				}
			}
			if seqs := escSeqs(in); len(seqs) > 0 {
				log.InfoLog.Printf("attach key sequences: %q", seqs) // escape sequences only, never typed text
			}
			if len(in) == 0 {
				continue
			}

			// Ctrl-q, Shift-Left or two backticks leave the agent for the list; the gate forwards everything else
			if gate.Feed(in) {
				gate.Stop()
				t.Detach()
				return
			}
		}
	}()

	t.monitorWindowSize()
	return t.attachCh, nil
}

// DetachSafely disconnects from the current tmux session without panicking
func (t *TmuxSession) DetachSafely() error {
	// Only detach if we're actually attached
	if t.attachCh == nil {
		return nil // Already detached
	}

	var errs []error

	// Close the attached pty session.
	if t.ptmx != nil {
		if err := t.ptmx.Close(); err != nil {
			errs = append(errs, fmt.Errorf("error closing attach pty session: %w", err))
		}
		t.ptmx = nil
	}

	// Clean up attach state
	if t.attachCh != nil {
		close(t.attachCh)
		t.attachCh = nil
	}

	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}

	if t.wg != nil {
		t.wg.Wait()
		t.wg = nil
	}

	t.ctx = nil

	if len(errs) > 0 {
		return fmt.Errorf("errors during detach: %v", errs)
	}
	return nil
}

// Detach disconnects from the current tmux session. It panics if detaching fails. At the moment, there's no
// way to recover from a failed detach.
func (t *TmuxSession) Detach() {
	// TODO: control flow is a bit messy here. If there's an error,
	// I'm not sure if we get into a bad state. Needs testing.
	defer func() {
		close(t.attachCh)
		t.attachCh = nil
		t.cancel = nil
		t.ctx = nil
		t.wg = nil
	}()

	// Order matters. The goroutines Attach started (the output copy and the window
	// size monitor) must be gone before Restore replaces t.ptmx: until then the monitor
	// resizes whatever t.ptmx is, and the copy would report the closed pty as a session
	// that ended without detaching. So: tell them it is a normal detach, close the
	// pty so the copy returns, wait for all of them, and only then restore.
	// This runs on the stdin goroutine, which is not in the wait group, so waiting
	// here cannot deadlock.
	t.cancel()

	// Make the tmux client print, so that the output copy's waiting read returns now. Without this it
	// returned only when the agent printed or tmux redrew its status line, up to 15 seconds for an idle
	// agent (Curtis, 2026-12-10). The size is put back when the list takes the terminal again.
	if ws, err := pty.GetsizeFull(t.ptmx); err == nil && ws.Rows > 2 {
		nudge := *ws
		nudge.Rows--
		_ = pty.Setsize(t.ptmx, &nudge)
	}

	// Close the attached pty session.
	err := t.ptmx.Close()
	if err != nil {
		// This is a fatal error. We can't detach if we can't close the PTY. It's better to just panic and have the
		// user re-invoke the program than to ruin their terminal pane.
		msg := fmt.Sprintf("error closing attach pty session: %v", err)
		log.ErrorLog.Println(msg)
		panic(msg)
	}
	t.wg.Wait()

	// Call t.Restore to set a new t.ptmx.
	if err = t.Restore(); err != nil {
		// This is a fatal error. Our invariant that a started TmuxSession always has a valid ptmx is violated.
		msg := fmt.Sprintf("error closing attach pty session: %v", err)
		log.ErrorLog.Println(msg)
		panic(msg)
	}
}

// Release closes this process's connection to the session (the pty running
// `tmux attach-session`) and leaves the session, and the program in it, running. It
// is for a caller that creates a session and then exits; Close would kill the session.
// It waits for the attach client to exit, so that none is left a zombie.
func (t *TmuxSession) Release() error {
	if t.ptmx == nil {
		return nil
	}
	err := t.ptmx.Close()
	t.ptmx = nil
	reapAttach(t.attachCmd)
	t.attachCmd = nil
	if err != nil {
		return fmt.Errorf("error closing PTY: %w", err)
	}
	return nil
}

// attachReapWait is how long Release waits for the attach client to exit.
var attachReapWait = 2 * time.Second

// reapAttach waits for an attach client whose pty has been closed. The client exits
// on that hangup; one that has not after attachReapWait is killed, which ends the
// client and not the session, and is given as long again. (A test factory does not
// start the command, and there is nothing to wait for.)
func reapAttach(attachCmd *exec.Cmd) {
	if attachCmd == nil || attachCmd.Process == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_ = attachCmd.Wait()
		close(done)
	}()
	select {
	case <-done:
		return
	case <-time.After(attachReapWait):
	}
	_ = attachCmd.Process.Kill()
	select {
	case <-done:
	case <-time.After(attachReapWait):
		log.WarningLog.Printf("tmux attach client %d did not exit", attachCmd.Process.Pid)
	}
}

// Close terminates the tmux session and cleans up resources
func (t *TmuxSession) Close() error {
	var errs []error

	if t.ptmx != nil {
		if err := t.ptmx.Close(); err != nil {
			errs = append(errs, fmt.Errorf("error closing PTY: %w", err))
		}
		t.ptmx = nil
	}

	cmd := exec.Command("tmux", "kill-session", "-t", t.exactTarget())
	if err := t.cmdExec.Run(cmd); err != nil {
		errs = append(errs, fmt.Errorf("error killing tmux session: %w", err))
	} else {
		t.created = false
	}

	if len(errs) == 0 {
		return nil
	}
	if len(errs) == 1 {
		return errs[0]
	}

	errMsg := "multiple errors occurred during cleanup:"
	for _, err := range errs {
		errMsg += "\n  - " + err.Error()
	}
	return errors.New(errMsg)
}

// SetDetachedSize set the width and height of the session while detached. This makes the
// tmux output conform to the specified shape.
func (t *TmuxSession) SetDetachedSize(width, height int) error {
	return t.updateWindowSize(width, height)
}

// updateWindowSize updates the window size of the PTY.
func (t *TmuxSession) updateWindowSize(cols, rows int) error {
	return pty.Setsize(t.ptmx, &pty.Winsize{
		Rows: uint16(rows),
		Cols: uint16(cols),
		X:    0,
		Y:    0,
	})
}

func (t *TmuxSession) DoesSessionExist() bool {
	// Using "-t name" does a prefix match, which is wrong. `-t=` does an exact match.
	existsCmd := exec.Command("tmux", "has-session", fmt.Sprintf("-t=%s", t.sanitizedName))
	return t.cmdExec.Run(existsCmd) == nil
}

// CapturePaneContent captures the content of the tmux pane
func (t *TmuxSession) CapturePaneContent() (string, error) {
	// Add -e flag to preserve escape sequences (ANSI color codes)
	cmd := exec.Command("tmux", "capture-pane", "-p", "-e", "-J", "-t", t.exactTarget()+":")
	output, err := t.cmdExec.Output(cmd)
	if err != nil {
		return "", fmt.Errorf("error capturing pane content: %v", err)
	}
	return string(output), nil
}

// CapturePaneVisual captures the pane as it is laid out on screen: unlike
// CapturePaneContent it does not join wrapped lines (-J), so no row is wider than the
// pane and a preview can show it without cutting text off.
func (t *TmuxSession) CapturePaneVisual() (string, error) {
	cmd := exec.Command("tmux", "capture-pane", "-p", "-e", "-t", t.exactTarget()+":")
	output, err := t.cmdExec.Output(cmd)
	if err != nil {
		return "", fmt.Errorf("error capturing pane content: %v", err)
	}
	return string(output), nil
}

// CapturePaneHistoryVisual captures the whole scrollback and the screen, like
// CapturePaneVisual does for the screen alone: wrapped lines stay as laid out.
func (t *TmuxSession) CapturePaneHistoryVisual() (string, error) {
	cmd := exec.Command("tmux", "capture-pane", "-p", "-e", "-S", "-", "-E", "-", "-t", t.exactTarget()+":")
	output, err := t.cmdExec.Output(cmd)
	if err != nil {
		return "", fmt.Errorf("failed to capture tmux pane history: %v", err)
	}
	return string(output), nil
}

// CapturePaneContentWithOptions captures the pane content with additional options
// start and end specify the starting and ending line numbers (use "-" for the start/end of history)
func (t *TmuxSession) CapturePaneContentWithOptions(start, end string) (string, error) {
	// Add -e flag to preserve escape sequences (ANSI color codes)
	cmd := exec.Command("tmux", "capture-pane", "-p", "-e", "-J", "-S", start, "-E", end, "-t", t.exactTarget()+":")
	output, err := t.cmdExec.Output(cmd)
	if err != nil {
		return "", fmt.Errorf("failed to capture tmux pane content with options: %v", err)
	}
	return string(output), nil
}

// CleanupSessions kills all tmux sessions that start with "session-"
func CleanupSessions(cmdExec cmd.Executor) error {
	// First try to list sessions
	cmd := exec.Command("tmux", "ls")
	output, err := cmdExec.Output(cmd)

	// If there's an error and it's because no server is running, that's fine
	// Exit code 1 typically means no sessions exist
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return nil // No sessions to clean up
		}
		return fmt.Errorf("failed to list tmux sessions: %v", err)
	}

	re := regexp.MustCompile(fmt.Sprintf(`%s.*:`, TmuxPrefix))
	matches := re.FindAllString(string(output), -1)
	for i, match := range matches {
		matches[i] = match[:strings.Index(match, ":")]
	}

	for _, match := range matches {
		log.InfoLog.Printf("cleaning up session: %s", match)
		// An exact target: a plain name also matches a session it is a prefix of.
		if err := cmdExec.Run(exec.Command("tmux", "kill-session", "-t", "="+match)); err != nil {
			return fmt.Errorf("failed to kill tmux session %s: %v", match, err)
		}
	}
	return nil
}
