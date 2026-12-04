package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"claude-squad/config"
	"claude-squad/log"
	"claude-squad/session"
	"claude-squad/session/tmux"

	"github.com/spf13/cobra"
)

// sendRow accepts a title only if its native tmux name identifies one saved instance.
// An optional creation time also binds a queued message to its original generation.
func sendRow(rows []session.InstanceData, title string, generation time.Time) (session.InstanceData, error) {
	var selected session.InstanceData
	matches := 0
	for _, row := range rows {
		if tmux.SessionName(row.Title) == tmux.SessionName(title) {
			selected = row
			matches++
		}
	}
	if matches != 1 || selected.Title != title || selected.CreatedAt.IsZero() {
		return session.InstanceData{}, errors.New("no unique exact registered instance")
	}
	if !generation.IsZero() && !selected.CreatedAt.Equal(generation) {
		return session.InstanceData{}, session.ErrInstanceReplaced
	}
	if selected.Creating || selected.Status == session.Paused {
		return session.InstanceData{}, &exitError{exitNotReady, errors.New("instance is paused or still starting")}
	}
	return selected, nil
}

func newSendCmd() *cobra.Command {
	var o newOptions
	var generation string
	cmd := &cobra.Command{
		Use:   "send --title <title> (--prompt <text> | --prompt-file <file>)",
		Short: "Deliver a message to one existing agent",
		Args:  cobra.NoArgs, SilenceUsage: true, SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			o.promptSet, o.promptFileSet = cmd.Flags().Changed("prompt"), cmd.Flags().Changed("prompt-file")
			prompt, err := o.validate(os.ReadFile)
			if err != nil {
				return err
			}
			if prompt == "" || !utf8.ValidString(prompt) || strings.IndexFunc(prompt, func(r rune) bool {
				return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
			}) >= 0 {
				return errors.New("supply a text prompt without terminal control characters")
			}
			var expected time.Time
			if cmd.Flags().Changed("created-at") {
				expected, err = time.Parse(time.RFC3339Nano, generation)
				if err != nil || expected.IsZero() {
					return errors.New("invalid --created-at generation")
				}
			}
			if err := log.Open(false); err != nil {
				return err
			}
			defer log.CloseQuiet()
			resolve := func(generation time.Time) (session.InstanceData, error) {
				state, err := config.LoadStateStrict()
				if err != nil {
					return session.InstanceData{}, err
				}
				store, err := session.NewStorage(state)
				if err != nil {
					return session.InstanceData{}, err
				}
				rows, err := store.LoadInstancesRaw()
				if err != nil {
					return session.InstanceData{}, err
				}
				return sendRow(rows, o.title, generation)
			}
			row, err := resolve(expected)
			if err != nil {
				return err
			}
			kind := tmux.KindOf(row.Program, o.agentKind)
			if kind == "" {
				return errors.New("unknown agent kind; specify the kind of the registered agent")
			}
			target := tmux.NewTmuxSession(row.Title, row.Program)
			target.SetKind(kind)
			unlock, err := config.LockDelivery(tmux.SessionName(row.Title))
			if err != nil {
				return &exitError{exitNotReady, err}
			}
			defer unlock()
			if err := target.BindForSend(row.CreatedAt); err != nil {
				return &exitError{exitNotReady, err}
			}
			if uint64(o.readyTimeout) > (1<<63-1)/uint64(time.Second) {
				return errors.New("--ready-timeout is too large")
			}
			if target.WaitReady(time.Duration(o.readyTimeout)*time.Second) != tmux.Ready {
				return &exitError{exitNotReady, errors.New("target did not become ready; nothing sent")}
			}
			current, err := resolve(row.CreatedAt)
			if err != nil {
				return err
			}
			if current.Program != row.Program || current.Worktree != row.Worktree || current.Branch != row.Branch {
				return session.ErrInstanceReplaced
			}
			confirmed, err := target.SubmitPrompt(prompt)
			if errors.Is(err, tmux.ErrTargetNotIdle) {
				return &exitError{exitNotReady, err}
			}
			if err != nil || !confirmed {
				return &exitError{exitSendIncomplete, errors.New("submission uncertain; check the agent receipt before retrying")}
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "submitted")
			if err != nil {
				return &exitError{exitSendIncomplete, err}
			}
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&o.title, "title", "", "Exact title of the registered agent")
	flags.StringVar(&generation, "created-at", "", "Expected RFC3339 creation time for queued messages")
	flags.StringVar(&o.prompt, "prompt", "", "Message to deliver")
	flags.StringVar(&o.promptFile, "prompt-file", "", "Read the message from a file")
	flags.StringVar(&o.agentKind, "agent-kind", "", "Provider run by a registered launcher")
	flags.IntVar(&o.readyTimeout, "ready-timeout", int(defaultReadyTimeout/time.Second), "Maximum seconds to wait for an idle agent")
	return cmd
}
