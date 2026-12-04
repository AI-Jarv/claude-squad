package main

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"claude-squad/config"
	"claude-squad/log"
	"claude-squad/session"
	"claude-squad/session/tmux"
	"github.com/spf13/cobra"
)

func newHoldCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "hold --title <title>", Short: "Stop one registered agent and keep its worktree", Args: cobra.NoArgs, SilenceUsage: true}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if err := log.Open(false); err != nil {
			return err
		}
		defer log.CloseQuiet()
		return requestedLifecycle(cmd, "hold")
	}
	lifecycleFlags(cmd)
	return cmd
}

func lifecycleFlags(cmd *cobra.Command) {
	cmd.Flags().String("title", "", "Exact registered title")
	cmd.Flags().String("created-at", "", "Expected RFC3339 creation time")
}

func requestedLifecycle(cmd *cobra.Command, operation string) error {
	title, _ := cmd.Flags().GetString("title")
	if strings.TrimSpace(title) == "" || strings.ContainsAny(title, "\r\n\t") {
		return errors.New("an exact --title is required")
	}
	var expected time.Time
	if cmd.Flags().Changed("created-at") {
		text, _ := cmd.Flags().GetString("created-at")
		var err error
		expected, err = time.Parse(time.RFC3339Nano, text)
		if err != nil || expected.IsZero() {
			return errors.New("invalid --created-at generation")
		}
	}
	var executionID string
	if cmd.Flags().Changed("execution-id") {
		executionID, _ = cmd.Flags().GetString("execution-id")
		if operation != "recover" || expected.IsZero() || !tmux.ValidExecutionID(executionID) {
			return errors.New("--execution-id requires an exact birth and a 64-character lowercase hexadecimal identity")
		}
	}
	result, err := controlExecution(title, expected, operation, executionID)
	if err == nil {
		_, err = fmt.Fprintln(cmd.OutOrStdout(), result)
	}
	return err
}

// A path that still exists can have been replaced by a different checkout.
// Match the stored worktree root, branch and repository before restarting a program.
func verifiedWorktree(row *session.InstanceData) error {
	git := func(dir string, args ...string) (string, error) {
		if !filepath.IsAbs(dir) {
			return "", errors.New("missing absolute repository path")
		}
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	tree := row.Worktree.WorktreePath
	top, err := git(tree, "rev-parse", "--show-toplevel")
	if err != nil {
		return errors.New("registered worktree is unavailable")
	}

	same := func(a, b string) bool {
		p, err := filepath.EvalSymlinks(a)
		if err != nil {
			return false
		}
		r, err := filepath.EvalSymlinks(b)
		return err == nil && p == r
	}
	if !same(tree, top) {
		return errors.New("registered path is not the root of its worktree")
	}
	branch, err := git(tree, "symbolic-ref", "--short", "HEAD")
	if err != nil || branch != row.Branch || branch != row.Worktree.BranchName {
		return errors.New("registered worktree branch changed")
	}
	common, err := git(tree, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	repo, err := git(row.Worktree.RepoPath, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || !same(common, repo) {
		return errors.New("worktree belongs to a different repository")
	}
	return nil
}

func controlLane(title string, expected time.Time, operation string) (string, error) {
	return controlExecution(title, expected, operation, "")
}

func controlExecution(title string, expected time.Time, operation, executionID string) (string, error) {
	if executionID != "" && (operation != "recover" || expected.IsZero() || !tmux.ValidExecutionID(executionID)) {
		return "", errors.New("invalid targeted execution binding")
	}
	unlock, err := config.LockDelivery(tmux.SessionName(title))
	if err != nil {
		return "", err
	}
	defer unlock()
	state, err := config.LoadStateStrict()
	if err != nil {
		return "", err
	}
	store, err := session.NewStorage(state)
	if err != nil {
		return "", err
	}
	var created *session.Instance
	if operation == "hold" {
		// Persist intent before stopping the native process so a crash cannot cause a global recovery to wake it.
		err = store.ControlRegistered(title, expected, func(row *session.InstanceData) error {
			target := tmux.NewTmuxSession(row.Title, row.Program)
			if _, err := target.ObserveGeneration(row.CreatedAt); err != nil {
				return err
			}
			if err := verifiedWorktree(row); err != nil {
				return err
			}
			expected = row.CreatedAt
			row.Held, row.Status = true, session.Paused
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	result := ""
	err = store.ControlRegistered(title, expected, func(row *session.InstanceData) error {
		if operation == "global" && (row.Held || row.Status == session.Paused) {
			result = "held or paused"
			return nil
		}
		target := tmux.NewTmuxSession(row.Title, row.Program)
		id, err := target.ObserveExecution(row.CreatedAt, executionID)
		if err != nil {
			return err
		}
		if operation == "hold" {
			if !row.Held {
				return errors.New("hold was changed by another operator")
			}
			if id != "" {
				if err := target.StopGeneration(row.CreatedAt, id); err != nil {
					return err
				}
			}
			result = "held"
			return nil
		}
		if !row.Held && row.Status == session.Paused {
			return errors.New("this is a dashboard pause; use dashboard resume")
		}
		if err := verifiedWorktree(row); err != nil {
			return err
		}
		if id == "" {
			created, err = session.RecoverInstanceForExecution(*row, executionID)
			if err != nil {
				return err
			}
			result = "recovered"
		} else {
			result = "already running"
		}
		row.Held, row.Status = false, session.Running
		return nil
	})
	if created != nil {
		if err != nil {
			if stopErr := created.AbortRecovery(); stopErr != nil {
				return "", errors.Join(err, stopErr)
			}
		} else if releaseErr := created.Release(); releaseErr != nil {
			return "", fmt.Errorf("recovered; inspect the native session: %w", releaseErr)
		}
	}
	return result, err
}
