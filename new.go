package main

import (
	"claude-squad/app"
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
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// Exit codes of `new`. They are part of its interface: a lane supervisor decides what
// to do next from them.
const (
	exitFailed         = 1 // not created; nothing left behind, or the leftovers are listed
	exitNotReady       = 2 // created and saved; the agent was not ready in time; nothing was sent
	exitSendIncomplete = 3 // created and saved; sending failed part-way; do not retry blindly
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
	branch       string
	prompt       string
	promptFile   string
	readyTimeout int // seconds
	json         bool
}

// newAgent is the part of a started instance that `new` uses.
type newAgent interface {
	WaitForCliReady(timeout time.Duration) bool
	SendPrompt(prompt string) error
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
	stdout  io.Writer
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
	if o.prompt != "" && o.promptFile != "" {
		return "", errors.New("--prompt and --prompt-file cannot be used together")
	}
	if o.readyTimeout <= 0 {
		return "", errors.New("--ready-timeout must be a positive number of seconds")
	}
	prompt := o.prompt
	if o.promptFile != "" {
		b, err := readFile(o.promptFile)
		if err != nil {
			return "", fmt.Errorf("cannot read --prompt-file: %w", err)
		}
		prompt = string(b)
		if strings.TrimSpace(prompt) == "" {
			return "", fmt.Errorf("--prompt-file %s is empty", o.promptFile)
		}
	}
	return prompt, nil
}

// runNew is the command. The error it returns carries the exit status (see exitCode).
func runNew(o newOptions, path string, d newDeps) error {
	prompt, err := o.validate(os.ReadFile)
	if err != nil {
		return &exitError{exitFailed, err}
	}

	// Steps 1 to 3: reserve, create and start, save the real state. Part 2's routine
	// does all three, and removes what it made and the reservation if one fails.
	agent, err := d.create(session.CreateOptions{
		InstanceOptions: session.InstanceOptions{
			Title:   o.title,
			Path:    path,
			Program: d.program(o.program),
			Branch:  o.branch,
		},
		Limit: app.GlobalInstanceLimit,
	})
	if err != nil {
		return &exitError{exitFailed, describeCreateError(err)}
	}

	// From here the instance exists and is saved. The result is printed before the
	// prompt is sent, so a caller learns what was made whatever the exit code is.
	if err := printSummary(d.stdout, agent.Summary(), o.json); err != nil {
		return &exitError{exitFailed, fmt.Errorf("created %s, but could not print the result: %w", o.title, err)}
	}
	if prompt == "" {
		return nil
	}

	// Step 4: the dashboard's own readiness wait and send.
	if !agent.WaitForCliReady(time.Duration(o.readyTimeout) * time.Second) {
		return &exitError{exitNotReady, fmt.Errorf(
			"%s was created, but the agent was not ready within %ds: nothing was sent", o.title, o.readyTimeout)}
	}
	if err := agent.SendPrompt(prompt); err != nil {
		return &exitError{exitSendIncomplete, fmt.Errorf(
			"%s was created, but sending the prompt failed part-way (the text may be in the agent's input box; do not retry blindly): %w",
			o.title, err)}
	}
	return nil
}

// describeCreateError adds to each refusal the way out of it.
func describeCreateError(err error) error {
	switch {
	case errors.Is(err, session.ErrSessionExists):
		return fmt.Errorf("not created: %w (it is not in the list, so it is not adopted; remove or rename it)", err)
	case errors.Is(err, git.ErrBranchExists):
		return fmt.Errorf("not created: %w (pass --branch to use an existing branch)", err)
	case errors.Is(err, session.ErrInstanceLimit):
		return fmt.Errorf("not created: %w (at most %d)", err, app.GlobalInstanceLimit)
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

var newFlags newOptions

var newCmd = &cobra.Command{
	Use:   "new --title <title>",
	Short: "Create an agent from the command line and optionally send it a prompt",
	Long: `Create and start an agent in the current git repository, as the dashboard would.
Prints one line on standard output: title, tmux session, branch, worktree (or one JSON
object with --json). Errors go to standard error.

Exit status:
  0  created, and the prompt (if any) was submitted
  1  not created; nothing left behind, or the leftovers are listed
  2  created and saved, but the agent was not ready in time; nothing was sent
  3  created and saved, but sending failed part-way; the text may be in the
     agent's input box, so do not retry blindly`,
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		log.Initialize(false)
		defer log.Close()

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
		return runNew(newFlags, path, newDeps{
			create: func(opts session.CreateOptions) (newAgent, error) {
				inst, err := session.CreateInstance(storage, opts)
				if err != nil {
					return nil, err
				}
				return instanceAgent{inst}, nil
			},
			program: func(flag string) string { return resolveProgram(cfg, flag) },
			stdout:  cmd.OutOrStdout(),
		})
	},
}

func init() {
	f := newCmd.Flags()
	f.StringVar(&newFlags.title, "title", "", "Title of the new agent (required)")
	f.StringVar(&newFlags.program, "program", "", "Command or profile name to run (default: the configured program)")
	f.StringVar(&newFlags.branch, "branch", "", "Existing branch to work on (without it, a new branch is made)")
	f.StringVar(&newFlags.prompt, "prompt", "", "Prompt to send once the agent is ready")
	f.StringVar(&newFlags.promptFile, "prompt-file", "", "Read the prompt to send from this file")
	f.IntVar(&newFlags.readyTimeout, "ready-timeout", int(defaultReadyTimeout/time.Second), "Seconds to wait for the agent to be ready before sending the prompt")
	f.BoolVar(&newFlags.json, "json", false, "Print the result as one JSON object")
}
