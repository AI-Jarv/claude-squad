package main

import (
	"claude-squad/config"
	"claude-squad/log"
	"claude-squad/session"
	"claude-squad/session/git"
	"claude-squad/session/tmux"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

// Exit codes of `new`. They are part of its interface: a lane supervisor decides what
// to do next from them. A Go panic is never one of these by accident: it is turned
// into 1 before the instance exists and 3 after.
const (
	exitFailed         = 1 // not created; nothing left behind, or the leftovers are listed
	exitNotReady       = 2 // created and saved; the agent was not ready in time; nothing was sent
	exitSendIncomplete = 3 // created and saved; sending failed, or the agent ended; do not retry blindly
)

const defaultReadyTimeout = 30 * time.Second

// exitError is an error that carries the process exit status.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// exitCode is the exit status for the error a command returned: 0 for none, the
// typed status for an exitError, 1 for anything else.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	return 1
}

type newOptions struct {
	title        string
	program      string // a command or a profile name; empty means the configured default
	agentKind    string // "", or claude, codex, aider, gemini: what a launcher runs
	branch       string
	prompt       string
	promptFile   string
	readyTimeout int // seconds
	json         bool
	// promptSet and promptFileSet say the flag was given, even if empty.
	promptSet, promptFileSet bool
}

// newAgent is the part of a started instance that `new` uses.
type newAgent interface {
	WaitReady(timeout time.Duration) tmux.ReadyState
	// SubmitPrompt returns confirmed=true only when the agent itself showed it took the
	// prompt (see tmux.SubmitPrompt); nil with false is the weaker "the screen changed".
	SubmitPrompt(prompt string) (confirmed bool, err error)
	SetAgentKind(kind string)
	Release() error
	Summary() newSummary
}

type newSummary struct {
	Title    string `json:"title"`
	Session  string `json:"session"`
	Branch   string `json:"branch"`
	Worktree string `json:"worktree"`
}

// newDeps are what `new` needs from outside, so that its exit codes can be tested
// without a tmux server or a repository.
type newDeps struct {
	// create reserves, creates, starts and saves the instance (session.CreateInstance).
	create func(opts session.CreateOptions) (newAgent, error)
	// program resolves the --program value: a profile name or a command.
	program func(flag string) string
	// limit is the most instances that can exist (instance_limit in config.json). Zero
	// means config.DefaultInstanceLimit.
	limit  int
	stdout io.Writer
	stderr io.Writer
}

type instanceAgent struct{ *session.Instance }

func (a instanceAgent) Summary() newSummary {
	return newSummary{
		Title:    a.Title,
		Session:  tmux.SessionName(a.Title),
		Branch:   a.Branch,
		Worktree: a.ToInstanceData().Worktree.WorktreePath,
	}
}

// resolveProgram returns the command to run for the --program value: the program of
// the profile with that name, else the value itself; with no value, the configured
// default.
func resolveProgram(cfg *config.Config, flag string) string {
	if flag == "" {
		return cfg.GetProgram()
	}
	for _, p := range cfg.Profiles {
		if p.Name == flag {
			return p.Program
		}
	}
	return flag
}

// validate checks the arguments and returns the prompt to send ("" for none). It
// runs before anything is created.
func (o newOptions) validate(readFile func(string) ([]byte, error)) (string, error) {
	if strings.TrimSpace(o.title) == "" {
		return "", errors.New("--title is required")
	}
	// The title is printed in a tab-separated line and read back by a script.
	if strings.ContainsAny(o.title, "\t\r\n") {
		return "", errors.New("--title cannot contain a tab or a line break")
	}
	if o.promptSet && o.promptFileSet {
		return "", errors.New("--prompt and --prompt-file cannot be used together")
	}
	if o.readyTimeout <= 0 {
		return "", errors.New("--ready-timeout must be a positive number of seconds")
	}
	switch o.agentKind {
	case "", tmux.ProgramClaude, tmux.ProgramCodex, tmux.ProgramAider, tmux.ProgramGemini:
	default:
		return "", fmt.Errorf("--agent-kind must be claude, codex, aider or gemini, not %q", o.agentKind)
	}
	prompt := o.prompt
	if o.promptSet && strings.TrimSpace(prompt) == "" {
		return "", errors.New("--prompt is blank")
	}
	if o.promptFileSet {
		b, err := readFile(o.promptFile)
		if err != nil {
			return "", fmt.Errorf("cannot read --prompt-file: %w", err)
		}
		prompt = string(b)
		if strings.TrimSpace(prompt) == "" {
			return "", fmt.Errorf("--prompt-file %q is empty or blank", o.promptFile)
		}
	}
	return prompt, nil
}

// runNew is the command. The error it returns carries the exit status (see exitCode).
func runNew(o newOptions, path string, d newDeps) (err error) {
	// A panic must not leave as Go's own exit status 2, which here means "created,
	// nothing sent". Before the instance exists it is a failure; after, it is 3.
	created := false
	defer func() {
		if r := recover(); r != nil {
			if created {
				err = &exitError{exitSendIncomplete, fmt.Errorf("internal error after %s was created (it exists; check it before sending anything): %v", o.title, r)}
			} else {
				err = &exitError{exitFailed, fmt.Errorf("internal error while creating %s (check the list, worktrees and tmux for leftovers): %v", o.title, r)}
			}
		}
	}()

	prompt, err := o.validate(os.ReadFile)
	if err != nil {
		return &exitError{exitFailed, err}
	}

	program := d.program(o.program)

	// A prompt of several lines goes in as one paste only to a program that has asked
	// for bracketed paste. Otherwise each line would be a message of its own. The kind
	// is known from the program and --agent-kind alone, so this is refused before
	// anything is made.
	if prompt != "" && tmux.KindOf(program, o.agentKind) == "" && strings.ContainsAny(strings.TrimRight(prompt, "\r\n"), "\r\n") {
		return &exitError{exitFailed, fmt.Errorf(
			"not created: the prompt has several lines and the kind of agent (%q) is not known, "+
				"so it could arrive as several messages (pass --agent-kind claude, codex, aider or gemini)", program)}
	}

	limit := d.limit
	if limit <= 0 {
		limit = config.DefaultInstanceLimit
	}

	// Steps 1 to 3: reserve, create and start, save the real state. Part 2's routine
	// does all three, and removes what it made and the reservation if one fails.
	agent, err := d.create(session.CreateOptions{
		InstanceOptions: session.InstanceOptions{
			Title:   o.title,
			Path:    path,
			Program: program,
			Branch:  o.branch,
		},
		Limit: limit,
	})
	if err != nil {
		return &exitError{exitFailed, describeCreateError(err, limit)}
	}
	created = true
	// This process is about to exit, not to keep the session: let go of it, and of
	// the attach client, whichever way it ends.
	defer func() {
		if relErr := agent.Release(); relErr != nil {
			fmt.Fprintf(d.stderr, "warning: releasing the session of %s: %v\n", o.title, relErr)
		}
	}()
	agent.SetAgentKind(o.agentKind)

	// From here the instance exists and is saved, so the exit status is never 1. The
	// result is printed before the prompt is sent, so a caller learns what was made
	// whatever the status is. A failure to print is reported, not fatal.
	if err := printSummary(d.stdout, agent.Summary(), o.json); err != nil {
		fmt.Fprintf(d.stderr, "warning: %s was created, but its result could not be printed: %v\n", o.title, err)
	}
	if prompt == "" {
		return nil
	}

	// Step 4: the dashboard's readiness wait, then one paste and one submission.
	switch agent.WaitReady(time.Duration(o.readyTimeout) * time.Second) {
	case tmux.Ready:
	case tmux.SessionGone:
		return &exitError{exitSendIncomplete, fmt.Errorf(
			"%s was created, but its tmux session ended before the agent was ready (the program probably exited); "+
				"nothing was sent, and sending again will not work: the entry, worktree and branch remain, to be recovered or deleted",
			o.title)}
	default:
		return &exitError{exitNotReady, fmt.Errorf(
			"%s was created, but the agent was not ready within %ds: nothing was sent", o.title, o.readyTimeout)}
	}
	confirmed, err := agent.SubmitPrompt(prompt)
	if err != nil {
		return &exitError{exitSendIncomplete, fmt.Errorf(
			"%s was created, but sending the prompt failed or could not be confirmed (the text may be in the agent's input box; do not retry blindly): %w",
			o.title, err)}
	}
	if !confirmed {
		fmt.Fprintf(d.stderr, "note: the prompt was submitted to %s, but that is unconfirmed: the screen changed, and the kind of agent is not known well enough to see it took the text (pass --agent-kind)\n", o.title)
	}
	return nil
}

// describeCreateError adds to each refusal the way out of it.
func describeCreateError(err error, limit int) error {
	switch {
	case errors.Is(err, session.ErrTitleExists):
		return fmt.Errorf("not created: %w (choose another --title)", err)
	case errors.Is(err, session.ErrSessionExists):
		return fmt.Errorf("not created: %w (it is not in the list, so it is not adopted; remove or rename it)", err)
	case errors.Is(err, git.ErrBranchExists):
		return fmt.Errorf("not created: %w (pass --branch to use an existing branch)", err)
	case errors.Is(err, session.ErrInstanceLimit):
		return fmt.Errorf("not created: %w (at most %d; the limit is the instance_limit setting in config.json)", err, limit)
	}
	return fmt.Errorf("not created: %w", err)
}

func printSummary(w io.Writer, s newSummary, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(w).Encode(s)
	}
	_, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Title, s.Session, s.Branch, s.Worktree)
	return err
}

// newNewCmd makes the command with its own flags, so a test can run it more than once.
func newNewCmd() *cobra.Command {
	var o newOptions
	cmd := &cobra.Command{
		Use:   "new --title <title>",
		Short: "Create an agent from the command line and optionally send it a prompt",
		Long: `Create and start an agent in the current git repository, as the dashboard would.
Prints one line on standard output: title, tmux session, branch, worktree (or one JSON
object with --json). Errors go to standard error.

Exit status:
  0  created, and the prompt (if any) was submitted
  1  not created; nothing left behind, or the leftovers are listed
  2  created and saved, but the agent was not ready in time; nothing was sent
  3  created and saved, but sending failed or could not be confirmed, or the agent
     ended first: the text may be in the agent's input box, so do not retry blindly`,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			defer func() {
				// Anything that goes wrong before runNew is a failure to create.
				if r := recover(); r != nil {
					err = &exitError{exitFailed, fmt.Errorf("internal error: %v", r)}
				}
			}()
			// A closed standard output must not kill the command once the instance exists:
			// the write fails with an error, which is only a warning (see runNew).
			signal.Ignore(syscall.SIGPIPE)
			defer signal.Reset(syscall.SIGPIPE)

			fl := cmd.Flags()
			o.promptSet = fl.Changed("prompt")
			o.promptFileSet = fl.Changed("prompt-file")

			// Standard output carries the result and nothing else: the log goes to a file.
			if err := log.Open(false); err != nil {
				return &exitError{exitFailed, err}
			}
			defer log.CloseQuiet()

			path, err := filepath.Abs(".")
			if err != nil {
				return &exitError{exitFailed, fmt.Errorf("failed to get current directory: %w", err)}
			}
			if !git.IsGitRepo(path) {
				return &exitError{exitFailed, fmt.Errorf("%s must be run from within a git repository", binName)}
			}
			state, err := config.LoadStateStrict()
			if err != nil {
				return &exitError{exitFailed, fmt.Errorf("failed to load state: %w", err)}
			}
			storage, err := session.NewStorage(state)
			if err != nil {
				return &exitError{exitFailed, fmt.Errorf("failed to initialize storage: %w", err)}
			}
			cfg := config.LoadConfig()
			return runNew(o, path, newDeps{
				create: func(opts session.CreateOptions) (newAgent, error) {
					inst, err := session.CreateInstance(storage, opts)
					if err != nil {
						return nil, err
					}
					return instanceAgent{inst}, nil
				},
				program: func(flag string) string { return resolveProgram(cfg, flag) },
				limit:   cfg.GetInstanceLimit(),
				stdout:  cmd.OutOrStdout(),
				stderr:  cmd.ErrOrStderr(),
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.title, "title", "", "Title of the new agent (required)")
	f.StringVar(&o.program, "program", "", "Command or profile name to run (default: the configured program)")
	f.StringVar(&o.agentKind, "agent-kind", "", "What the program runs, if its name does not say (claude, codex, aider or gemini), for readiness detection")
	f.StringVar(&o.branch, "branch", "", "Existing branch to work on (without it, a new branch is made)")
	f.StringVar(&o.prompt, "prompt", "", "Prompt to send once the agent is ready")
	f.StringVar(&o.promptFile, "prompt-file", "", "Read the prompt to send from this file")
	f.IntVar(&o.readyTimeout, "ready-timeout", int(defaultReadyTimeout/time.Second), "Seconds to wait for the agent to be ready before sending the prompt")
	f.BoolVar(&o.json, "json", false, "Print the result as one JSON object")
	return cmd
}

var newCmd = newNewCmd()
