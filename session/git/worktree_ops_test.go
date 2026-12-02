package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupFromExistingBranch_RemovesOrphanedDirectory(t *testing.T) {
	tempHome := t.TempDir()
	originalHome := os.Getenv("HOME")
	if err := os.Setenv("HOME", tempHome); err != nil {
		t.Fatalf("set HOME: %v", err)
	}
	defer func() {
		_ = os.Setenv("HOME", originalHome)
	}()

	repoPath := filepath.Join(t.TempDir(), "repo")
	mustRunGit(t, "", "init", repoPath)
	mustRunGit(t, repoPath, "config", "user.name", "Test User")
	mustRunGit(t, repoPath, "config", "user.email", "test@example.com")

	readmePath := filepath.Join(repoPath, "README.md")
	if err := os.WriteFile(readmePath, []byte("hello\n"), 0644); err != nil {
		t.Fatalf("write README: %v", err)
	}

	mustRunGit(t, repoPath, "add", "README.md")
	mustRunGit(t, repoPath, "commit", "-m", "initial")
	mustRunGit(t, repoPath, "branch", "feature/test")

	worktreePath := filepath.Join(tempHome, ".claude-squad", "worktrees", "feature-test")
	if err := os.MkdirAll(worktreePath, 0755); err != nil {
		t.Fatalf("mkdir orphaned worktree: %v", err)
	}

	junkPath := filepath.Join(worktreePath, "orphan.txt")
	if err := os.WriteFile(junkPath, []byte("orphaned\n"), 0644); err != nil {
		t.Fatalf("write orphan marker: %v", err)
	}

	g := &GitWorktree{
		repoPath:         repoPath,
		worktreePath:     worktreePath,
		branchName:       "feature/test",
		isExistingBranch: true,
	}

	if err := g.Setup(); err != nil {
		t.Fatalf("Setup() error = %v", err)
	}

	if _, err := os.Stat(junkPath); !os.IsNotExist(err) {
		t.Fatalf("orphan marker still exists after Setup, err = %v", err)
	}

	if valid, err := g.IsValidWorktree(); err != nil {
		t.Fatalf("IsValidWorktree() error = %v", err)
	} else if !valid {
		t.Fatal("expected Setup() to recreate a valid worktree")
	}

	currentBranch := mustRunGit(t, worktreePath, "branch", "--show-current")
	if currentBranch != "feature/test\n" {
		t.Fatalf("current branch = %q, want %q", currentBranch, "feature/test\n")
	}
}

func TestSetupFromExistingBranch_RecordsBaseCommit(t *testing.T) {
	tempHome := t.TempDir()
	originalHome := os.Getenv("HOME")
	if err := os.Setenv("HOME", tempHome); err != nil {
		t.Fatalf("set HOME: %v", err)
	}
	defer func() {
		_ = os.Setenv("HOME", originalHome)
	}()

	repoPath := filepath.Join(t.TempDir(), "repo")
	mustRunGit(t, "", "init", repoPath)
	mustRunGit(t, repoPath, "config", "user.name", "Test User")
	mustRunGit(t, repoPath, "config", "user.email", "test@example.com")

	readmePath := filepath.Join(repoPath, "README.md")
	if err := os.WriteFile(readmePath, []byte("hello\n"), 0644); err != nil {
		t.Fatalf("write README: %v", err)
	}

	mustRunGit(t, repoPath, "add", "README.md")
	mustRunGit(t, repoPath, "commit", "-m", "initial")
	mustRunGit(t, repoPath, "branch", "feature/test")

	g := &GitWorktree{
		repoPath:         repoPath,
		worktreePath:     filepath.Join(tempHome, ".claude-squad", "worktrees", "feature-test"),
		branchName:       "feature/test",
		isExistingBranch: true,
	}

	if err := g.Setup(); err != nil {
		t.Fatalf("Setup() error = %v", err)
	}

	want := strings.TrimSpace(mustRunGit(t, repoPath, "rev-parse", "feature/test"))
	if got := g.GetBaseCommitSHA(); got != want {
		t.Fatalf("GetBaseCommitSHA() = %q, want %q", got, want)
	}
}

func mustRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmdArgs := args
	if dir != "" {
		cmdArgs = append([]string{"-C", dir}, args...)
	}

	cmd := exec.Command("git", cmdArgs...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, output)
	}
	return string(output)
}

// Resume re-runs Setup on the session's branch after Pause removed the worktree. By then
// the branch holds the session's own commits, which must not become the new base.
func TestSetup_KeepsBaseCommitAcrossResume(t *testing.T) {
	tempHome := t.TempDir()
	t.Setenv("HOME", tempHome)

	repoPath := filepath.Join(t.TempDir(), "repo")
	mustRunGit(t, "", "init", repoPath)
	mustRunGit(t, repoPath, "config", "user.name", "Test User")
	mustRunGit(t, repoPath, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repoPath, "README.md"), []byte("hello\n"), 0644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	mustRunGit(t, repoPath, "add", "README.md")
	mustRunGit(t, repoPath, "commit", "-m", "initial")

	worktreePath := filepath.Join(tempHome, ".claude-squad", "worktrees", "session")
	g := &GitWorktree{repoPath: repoPath, worktreePath: worktreePath, branchName: "session"}
	if err := g.Setup(); err != nil {
		t.Fatalf("Setup() error = %v", err)
	}
	base := g.GetBaseCommitSHA()

	if err := os.WriteFile(filepath.Join(worktreePath, "work.txt"), []byte("work\n"), 0644); err != nil {
		t.Fatalf("write work: %v", err)
	}
	if err := g.CommitChanges("[claudesquad] paused"); err != nil {
		t.Fatalf("CommitChanges() error = %v", err)
	}
	if err := g.Remove(); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}

	if err := g.Setup(); err != nil {
		t.Fatalf("Setup() after pause error = %v", err)
	}
	if got := g.GetBaseCommitSHA(); got != base {
		t.Fatalf("GetBaseCommitSHA() = %q, want original base %q", got, base)
	}
}

func newTestRepo(t *testing.T) (repoPath, worktreeDir string) {
	t.Helper()
	tempHome := t.TempDir()
	t.Setenv("HOME", tempHome)

	repoPath = filepath.Join(t.TempDir(), "repo")
	mustRunGit(t, "", "init", repoPath)
	mustRunGit(t, repoPath, "config", "user.name", "Test User")
	mustRunGit(t, repoPath, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repoPath, "README.md"), []byte("hello\n"), 0644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	mustRunGit(t, repoPath, "add", "README.md")
	mustRunGit(t, repoPath, "commit", "-m", "initial")
	return repoPath, filepath.Join(tempHome, ".claude-squad", "worktrees")
}

func hasBranch(repoPath, branch string) bool {
	return exec.Command("git", "-C", repoPath, "show-ref", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
}

// A new instance must not adopt a branch that already exists: Cleanup would later
// delete it as the instance's own.
func TestSetupNew_RefusesExistingBranch(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)
	mustRunGit(t, repoPath, "branch", "taken")

	g := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "taken"), branchName: "taken"}
	err := g.SetupNew()
	if !errors.Is(err, ErrBranchExists) {
		t.Fatalf("SetupNew() error = %v, want ErrBranchExists", err)
	}
	if err := g.Undo(); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	if !hasBranch(repoPath, "taken") {
		t.Fatal("the pre-existing branch was deleted")
	}
	if _, err := os.Stat(g.worktreePath); !os.IsNotExist(err) {
		t.Fatalf("a worktree was made for a refused branch, err = %v", err)
	}
}

// A branch that appears between Setup's check and the creation is neither deleted
// nor adopted.
func TestSetupNewWorktree_DoesNotDeleteABranchThatAppeared(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)
	mustRunGit(t, repoPath, "branch", "raced")

	g := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "raced"), branchName: "raced"}
	if err := g.setupNewWorktree(); err == nil {
		t.Fatal("setupNewWorktree() succeeded on an existing branch")
	}
	if err := g.Undo(); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	if !hasBranch(repoPath, "raced") {
		t.Fatal("the branch that appeared was deleted")
	}
}

// Undo removes the worktree and branch a new instance made, and for an instance on
// a branch it was asked to use, the worktree only.
func TestUndo_RemovesExactlyWhatSetupMade(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)
	mustRunGit(t, repoPath, "branch", "kept")

	fresh := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "fresh"), branchName: "fresh"}
	if err := fresh.SetupNew(); err != nil {
		t.Fatalf("SetupNew() error = %v", err)
	}
	if fresh.GetBaseCommitSHA() == "" {
		t.Fatal("base commit not recorded")
	}
	if got := mustRunGit(t, fresh.worktreePath, "branch", "--show-current"); got != "fresh\n" {
		t.Fatalf("current branch = %q, want fresh", got)
	}
	existing := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "kept"), branchName: "kept", isExistingBranch: true}
	if err := existing.SetupNew(); err != nil {
		t.Fatalf("SetupNew() on an existing branch error = %v", err)
	}

	for _, g := range []*GitWorktree{fresh, existing} {
		if err := g.Undo(); err != nil {
			t.Fatalf("Undo() error = %v", err)
		}
		if _, err := os.Stat(g.worktreePath); !os.IsNotExist(err) {
			t.Fatalf("worktree %s still exists, err = %v", g.worktreePath, err)
		}
	}
	if hasBranch(repoPath, "fresh") {
		t.Fatal("the branch Setup created was not removed")
	}
	if !hasBranch(repoPath, "kept") {
		t.Fatal("a branch the instance was asked to use was deleted")
	}
}

// Another writer can remove a creator's worktree before the creator undoes its work.
// Undo must still remove the branch the creator made, and report nothing left.
func TestUndo_WhenTheWorktreeIsAlreadyGone(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)

	g := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "fresh"), branchName: "fresh"}
	if err := g.SetupNew(); err != nil {
		t.Fatalf("SetupNew() error = %v", err)
	}
	mustRunGit(t, repoPath, "worktree", "remove", "-f", g.worktreePath)

	if err := g.Undo(); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	if hasBranch(repoPath, "fresh") {
		t.Fatal("the branch Setup created was not removed")
	}

	// And when only the directory was deleted, leaving git's record of it.
	g = &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "fresh2"), branchName: "fresh2"}
	if err := g.SetupNew(); err != nil {
		t.Fatalf("SetupNew() error = %v", err)
	}
	if err := os.RemoveAll(g.worktreePath); err != nil {
		t.Fatalf("remove worktree directory: %v", err)
	}
	if err := g.Undo(); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	if hasBranch(repoPath, "fresh2") {
		t.Fatal("the branch Setup created was not removed")
	}
}
