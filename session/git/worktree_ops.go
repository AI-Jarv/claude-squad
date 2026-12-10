package git

import (
	"claude-squad/log"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Setup creates a new worktree for the session
func (g *GitWorktree) Setup() error {
	return g.setup(false)
}

// SetupNew is Setup for an instance that is being created. A new instance's branch
// must not exist yet: Setup would reuse a branch of that name, and Cleanup would
// later delete it as if the instance had made it. SetupNew fails with ErrBranchExists
// instead, unless the worktree was made for that branch (NewGitWorktreeFromBranch).
func (g *GitWorktree) SetupNew() error {
	return g.setup(true)
}

func (g *GitWorktree) setup(isNew bool) error {
	// Ensure worktrees directory exists early (can be done in parallel with branch check)
	worktreesDir, err := getWorktreeDirectory()
	if err != nil {
		return fmt.Errorf("failed to get worktree directory: %w", err)
	}

	if err := os.MkdirAll(worktreesDir, 0755); err != nil {
		return err
	}

	// If this worktree uses a pre-existing branch, always set up from that branch
	// (it may exist locally or only on the remote).
	if g.isExistingBranch {
		return g.setupFromExistingBranch(isNew)
	}

	// Check if branch exists using git CLI (much faster than go-git PlainOpen)
	_, err = g.runGitCommand(g.repoPath, "show-ref", "--verify", fmt.Sprintf("refs/heads/%s", g.branchName))
	if err == nil {
		if isNew {
			return fmt.Errorf("%w: %s (if no instance uses it, remove it with `git branch -D %s`)",
				ErrBranchExists, g.branchName, g.branchName)
		}
		return g.setupFromExistingBranch(false)
	}
	return g.setupNewWorktree(isNew)
}

// clearPath makes the worktree path free for `git worktree add`. A new instance
// (isNew) has made nothing yet, so whatever is at its path is not its own: it fails
// with ErrWorktreePathTaken and removes nothing. Otherwise the path is the
// instance's from before it was paused, and what is left there is removed.
func (g *GitWorktree) clearPath(isNew bool) error {
	if !isNew {
		// Clean up any existing worktree first
		_, _ = g.runGitCommand(g.repoPath, "worktree", "remove", "-f", g.worktreePath) // Ignore error if worktree doesn't exist
		// If the directory is still there (orphaned, not registered with git), drop it so `git worktree add` won't fail.
		_ = os.RemoveAll(g.worktreePath)
		return nil
	}
	if _, err := os.Lstat(g.worktreePath); err == nil {
		return fmt.Errorf("%w: %s", ErrWorktreePathTaken, g.worktreePath)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("failed to check worktree path %s: %w", g.worktreePath, err)
	}
	registered, err := g.isRegistered()
	if err != nil {
		return fmt.Errorf("failed to check worktree path %s: %w", g.worktreePath, err)
	}
	if registered {
		return fmt.Errorf("%w: %s is a registered worktree whose directory is missing (`git worktree prune` clears it)",
			ErrWorktreePathTaken, g.worktreePath)
	}
	return nil
}

// isRegistered reports whether git has a worktree recorded at the worktree path,
// whether or not its directory is there.
func (g *GitWorktree) isRegistered() (bool, error) {
	output, err := g.runGitCommand(g.repoPath, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	want := canonicalPath(g.worktreePath)
	for _, line := range strings.Split(output, "\n") {
		if path, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "worktree "); ok &&
			canonicalPath(filepath.FromSlash(path)) == want {
			return true, nil
		}
	}
	return false, nil
}

// canonicalPath resolves the symlinks in path, or in its parent if path itself is
// missing: git lists worktrees by resolved path.
func canonicalPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return filepath.Clean(path)
}

// addFailed is called with the error of a failed `git worktree add`. git can fail
// after it has registered the worktree and made its directory, as when a
// post-checkout hook exits non-zero. The path was free, or cleared, a moment before,
// so what is there now is this Setup's: it is removed, or named in the error.
func (g *GitWorktree) addFailed(addErr error) error {
	registered, regErr := g.isRegistered()
	if _, statErr := os.Lstat(g.worktreePath); regErr == nil && !registered && os.IsNotExist(statErr) {
		return addErr
	}
	// Either something is there, or git's registry could not be read and so it is not
	// known that nothing is: remove what can be, and say what could not be checked.
	g.madeWorktree = true
	err := g.undoWorktree()
	switch {
	case err != nil:
		return fmt.Errorf("%w (left behind: worktree %s: %v)", addErr, g.worktreePath, err)
	case regErr != nil:
		return fmt.Errorf("%w (worktree %s: unverified, git's worktree list could not be read: %v)", addErr, g.worktreePath, regErr)
	}
	return addErr
}

// setupFromExistingBranch creates a worktree from an existing branch
func (g *GitWorktree) setupFromExistingBranch(isNew bool) error {
	// Directory already created in Setup(), skip duplicate creation

	if err := g.clearPath(isNew); err != nil {
		return err
	}

	// Check if the local branch exists
	_, localErr := g.runGitCommand(g.repoPath, "show-ref", "--verify", fmt.Sprintf("refs/heads/%s", g.branchName))
	if localErr != nil {
		// Local branch doesn't exist — check if remote tracking branch exists
		_, remoteErr := g.runGitCommand(g.repoPath, "show-ref", "--verify", fmt.Sprintf("refs/remotes/origin/%s", g.branchName))
		if remoteErr != nil {
			return fmt.Errorf("branch %s not found locally or on remote", g.branchName)
		}
		// Create a local tracking branch via worktree add -b
		_, err := g.runGitCommand(g.repoPath, "worktree", "add", "-b", g.branchName, g.worktreePath, fmt.Sprintf("origin/%s", g.branchName))
		// Even a failed add may have created the local branch.
		_, refErr := g.runGitCommand(g.repoPath, "show-ref", "--verify", fmt.Sprintf("refs/heads/%s", g.branchName))
		switch {
		case refErr == nil:
			g.madeLocalBranch = true
		case !strings.Contains(refErr.Error(), "not a valid ref"):
			// Not "the ref is absent": the check itself failed, so whether the add
			// made the branch is not known.
			g.localBranchUnverified = true
		}
		if err != nil {
			return g.addFailed(fmt.Errorf("failed to create worktree from remote branch %s: %w", g.branchName, err))
		}
		g.madeWorktree = true
		return g.recordBaseCommit()
	}

	// Create a new worktree from the existing local branch
	if _, err := g.runGitCommand(g.repoPath, "worktree", "add", g.worktreePath, g.branchName); err != nil {
		return g.addFailed(fmt.Errorf("failed to create worktree from branch %s: %w", g.branchName, err))
	}
	g.madeWorktree = true

	return g.recordBaseCommit()
}

// recordBaseCommit stores the commit the session starts from. Diffs are computed
// against it, so leaving it unset makes every git diff invocation fail with an
// ambiguous argument error once the session is running.
//
// An already-recorded base is kept: Resume re-runs Setup on the session's branch, whose
// HEAD by then includes the session's own commits (e.g. the pause commit).
func (g *GitWorktree) recordBaseCommit() error {
	if g.baseCommitSHA != "" {
		return nil
	}
	output, err := g.runGitCommand(g.worktreePath, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("failed to get base commit hash for branch %s: %w", g.branchName, err)
	}
	g.baseCommitSHA = strings.TrimSpace(output)
	return nil
}

// setupNewWorktree creates a new worktree from HEAD
func (g *GitWorktree) setupNewWorktree(isNew bool) error {
	if err := g.clearPath(isNew); err != nil {
		return err
	}

	output, err := g.runGitCommand(g.repoPath, "rev-parse", "HEAD")
	if err != nil {
		if strings.Contains(err.Error(), "fatal: ambiguous argument 'HEAD'") ||
			strings.Contains(err.Error(), "fatal: not a valid object name") ||
			strings.Contains(err.Error(), "fatal: HEAD: not a valid object name") {
			return fmt.Errorf("this appears to be a brand new repository: please create an initial commit before creating an instance")
		}
		return fmt.Errorf("failed to get HEAD commit hash: %w", err)
	}
	headCommit := strings.TrimSpace(string(output))
	g.baseCommitSHA = headCommit

	// Create a new worktree from the HEAD commit
	// Otherwise, we'll inherit uncommitted changes from the previous worktree.
	// This way, we can start the worktree with a clean slate.
	// TODO: we might want to give an option to use main/master instead of the current branch.
	//
	// The branch is made first and on its own. `git branch` fails if the name is
	// already a branch, so one that appeared since Setup looked is neither deleted
	// nor adopted, and what was made is known step by step.
	if _, err := g.runGitCommand(g.repoPath, "branch", g.branchName, headCommit); err != nil {
		return fmt.Errorf("failed to create branch %s: %w", g.branchName, err)
	}
	g.madeBranch = true
	if _, err := g.runGitCommand(g.repoPath, "worktree", "add", g.worktreePath, g.branchName); err != nil {
		return g.addFailed(fmt.Errorf("failed to create worktree from commit %s: %w", headCommit, err))
	}
	g.madeWorktree = true

	return nil
}

// Undo removes what Setup made in this process, and nothing else: the worktree if
// Setup added it, and the branch only if Setup created it as a new branch. A branch
// the instance was asked to use is never deleted, even when Setup made the local
// copy of it from the remote: then the error names it as kept. The error also names
// whatever could not be removed.
func (g *GitWorktree) Undo() error {
	var errs []error
	if g.madeWorktree {
		if err := g.undoWorktree(); err != nil {
			errs = append(errs, fmt.Errorf("worktree %s: %w", g.worktreePath, err))
		}
	}
	if g.madeLocalBranch {
		errs = append(errs, fmt.Errorf("branch %s: kept (this start created the local branch from origin/%s, and a requested branch is never deleted)",
			g.branchName, g.branchName))
	}
	if g.localBranchUnverified {
		errs = append(errs, fmt.Errorf("branch %s: unverified (checking whether this start created the local branch failed; check it, and delete it if it is not yours)",
			g.branchName))
	}
	// git refuses to delete a branch a worktree still has checked out.
	if g.madeBranch && !g.madeWorktree {
		if _, err := g.runGitCommand(g.repoPath, "branch", "-D", g.branchName); err != nil && !strings.Contains(err.Error(), "not found") {
			errs = append(errs, fmt.Errorf("branch %s: %w", g.branchName, err))
		} else {
			g.madeBranch = false
		}
	} else if g.madeBranch {
		errs = append(errs, fmt.Errorf("branch %s: its worktree is still there", g.branchName))
	}
	return g.combineErrors(errs)
}

// undoWorktree removes the worktree Setup made.
func (g *GitWorktree) undoWorktree() error {
	_, err := g.runGitCommand(g.repoPath, "worktree", "remove", "-f", g.worktreePath)
	if err != nil {
		if _, statErr := os.Stat(g.worktreePath); os.IsNotExist(statErr) {
			// Another writer may have removed it already. Then nothing is left but,
			// at most, git's record of it.
			err = g.pruneAndVerify()
		} else if registered, regErr := g.isRegistered(); regErr != nil {
			// Whether git has a record of the directory is not known, so it is not
			// removed: it may be a registered worktree.
			err = fmt.Errorf("%w (and git's worktree list could not be read, so the directory is unverified: %v)", err, regErr)
		} else if !registered {
			// A directory git has no record of, as a failed add can leave.
			err = os.RemoveAll(g.worktreePath)
		}
	}
	if err == nil {
		g.madeWorktree = false
	}
	return err
}

// pruneAndVerify prunes git's worktree records and then checks that the worktree's
// record is gone. A prune that succeeds can still leave one: git does not prune a
// locked worktree. If the registry cannot be read afterwards, the path is reported as
// unverified.
func (g *GitWorktree) pruneAndVerify() error {
	if err := g.Prune(); err != nil {
		return err
	}
	registered, err := g.isRegistered()
	switch {
	case err != nil:
		return fmt.Errorf("pruned, but git's worktree list could not be read, so the removal of %s is unverified: %w", g.worktreePath, err)
	case registered:
		return fmt.Errorf("pruned, but git still lists %s as a worktree (a locked worktree is not pruned: `git worktree unlock` it, then prune)", g.worktreePath)
	}
	return nil
}

// Cleanup removes the worktree and associated branch
func (g *GitWorktree) Cleanup() error {
	var errs []error

	// Check if worktree path exists before attempting removal
	if _, err := os.Stat(g.worktreePath); err == nil {
		// Remove the worktree using git command
		if _, err := g.runGitCommand(g.repoPath, "worktree", "remove", "-f", g.worktreePath); err != nil {
			errs = append(errs, err)
		}
	} else if !os.IsNotExist(err) {
		// Only append error if it's not a "not exists" error
		errs = append(errs, fmt.Errorf("failed to check worktree path: %w", err))
	}

	// Delete the branch using git CLI, but skip if this is a pre-existing branch
	if !g.isExistingBranch {
		if _, err := g.runGitCommand(g.repoPath, "branch", "-D", g.branchName); err != nil {
			// Only log if it's not a "branch not found" error
			if !strings.Contains(err.Error(), "not found") {
				errs = append(errs, fmt.Errorf("failed to remove branch %s: %w", g.branchName, err))
			}
		}
	}

	// Prune the worktree to clean up any remaining references
	if err := g.Prune(); err != nil {
		errs = append(errs, err)
	}

	if len(errs) > 0 {
		return g.combineErrors(errs)
	}

	return nil
}

// Remove removes the worktree but keeps the branch
func (g *GitWorktree) Remove() error {
	// Remove the worktree using git command
	if _, err := g.runGitCommand(g.repoPath, "worktree", "remove", "-f", g.worktreePath); err != nil {
		return fmt.Errorf("failed to remove worktree: %w", err)
	}

	return nil
}

// Prune removes all working tree administrative files and directories
func (g *GitWorktree) Prune() error {
	if _, err := g.runGitCommand(g.repoPath, "worktree", "prune"); err != nil {
		return fmt.Errorf("failed to prune worktrees: %w", err)
	}
	return nil
}

// CleanupWorktrees removes all worktrees and their associated branches
func CleanupWorktrees() error {
	worktreesDir, err := getWorktreeDirectory()
	if err != nil {
		return fmt.Errorf("failed to get worktree directory: %w", err)
	}

	entries, err := os.ReadDir(worktreesDir)
	if err != nil {
		return fmt.Errorf("failed to read worktree directory: %w", err)
	}

	// Get a list of all branches associated with worktrees
	cmd := exec.Command("git", "worktree", "list", "--porcelain")
	output, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("failed to list worktrees: %w", err)
	}

	// Parse the output to extract branch names
	worktreeBranches := make(map[string]string)
	currentWorktree := ""
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "worktree ") {
			currentWorktree = strings.TrimPrefix(line, "worktree ")
		} else if strings.HasPrefix(line, "branch ") {
			branchPath := strings.TrimPrefix(line, "branch ")
			// Extract branch name from refs/heads/branch-name
			branchName := strings.TrimPrefix(branchPath, "refs/heads/")
			if currentWorktree != "" {
				worktreeBranches[currentWorktree] = branchName
			}
		}
	}

	for _, entry := range entries {
		if entry.IsDir() {
			worktreePath := filepath.Join(worktreesDir, entry.Name())

			// Delete the branch associated with this worktree if found
			for path, branch := range worktreeBranches {
				if strings.Contains(path, entry.Name()) {
					// Delete the branch
					deleteCmd := exec.Command("git", "branch", "-D", branch)
					if err := deleteCmd.Run(); err != nil {
						// Log the error but continue with other worktrees
						log.ErrorLog.Printf("failed to delete branch %s: %v", branch, err)
					}
					break
				}
			}

			// Remove the worktree directory
			os.RemoveAll(worktreePath)
		}
	}

	// You have to prune the cleaned up worktrees.
	cmd = exec.Command("git", "worktree", "prune")
	_, err = cmd.Output()
	if err != nil {
		return fmt.Errorf("failed to prune worktrees: %w", err)
	}

	return nil
}
