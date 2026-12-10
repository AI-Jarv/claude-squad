package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	if err := g.setupNewWorktree(true); err == nil {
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

// A prune that succeeds leaves the record of a locked worktree whose directory is
// gone. Undo must say it is still there, not report success.
func TestUndo_ALockedRegistrationLeftAfterPruneIsReported(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)

	g := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "locked"), branchName: "locked"}
	if err := g.SetupNew(); err != nil {
		t.Fatalf("SetupNew() error = %v", err)
	}
	mustRunGit(t, repoPath, "worktree", "lock", g.worktreePath)
	if err := os.RemoveAll(g.worktreePath); err != nil {
		t.Fatalf("remove worktree directory: %v", err)
	}

	err := g.Undo()
	if err == nil {
		t.Fatal("Undo() = nil, but git still lists the locked worktree")
	}
	if !strings.Contains(err.Error(), "still lists") || !strings.Contains(err.Error(), g.worktreePath) {
		t.Fatalf("Undo() error = %v, want it to name the worktree git still lists", err)
	}
}

// failWorktreeList puts a `git` first on PATH that behaves as git does except that
// `git worktree list` fails, so that git's registry cannot be read while everything
// else, prune and remove included, works.
func failWorktreeList(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script shim")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not found")
	}
	dir := t.TempDir()
	// The calls are `git -C <path> worktree list ...`.
	shim := "#!/bin/sh\nif [ \"$3\" = worktree ] && [ \"$4\" = list ]; then echo 'shim: cannot read the registry' >&2; exit 1; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// When git's registry cannot be read, the removal of the path is unverified, and the
// error says so rather than reporting it gone.
func TestPruneAndVerify_ReportsAnUnreadableRegistry(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)
	g := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "x"), branchName: "x"}
	if err := g.pruneAndVerify(); err != nil {
		t.Fatalf("pruneAndVerify() on a clean repo error = %v", err)
	}

	failWorktreeList(t)
	err := g.pruneAndVerify()
	if err == nil {
		t.Fatal("pruneAndVerify() = nil, but the registry could not be read")
	}
	// It got past the prune and failed at the check, which is the code under test.
	if !strings.Contains(err.Error(), "unverified") || !strings.Contains(err.Error(), g.worktreePath) ||
		strings.Contains(err.Error(), "failed to prune") {
		t.Fatalf("pruneAndVerify() error = %v, want the removal named as unverified", err)
	}
}

// A directory that git's list cannot be asked about is not deleted: it may be a
// registered worktree. The error names it as unverified.
func TestUndoWorktree_KeepsADirectoryItCannotVerify(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)
	dir := filepath.Join(worktreeDir, "not-a-worktree")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	g := &GitWorktree{repoPath: repoPath, worktreePath: dir, branchName: "x", madeWorktree: true}

	failWorktreeList(t)
	err := g.undoWorktree()
	if err == nil || !strings.Contains(err.Error(), "unverified") {
		t.Fatalf("undoWorktree() error = %v, want the directory named as unverified", err)
	}
	if _, statErr := os.Stat(dir); statErr != nil {
		t.Fatalf("the directory was removed although it could not be verified: %v", statErr)
	}
	if !g.madeWorktree {
		t.Fatal("madeWorktree was cleared although the worktree was not removed")
	}
}

// After a failed add, an unreadable registry is no reason to say nothing was made.
func TestAddFailed_ReportsAnUnreadableRegistry(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)
	g := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "gone"), branchName: "x"}

	failWorktreeList(t)
	err := g.addFailed(errors.New("add failed"))
	if err == nil || !strings.Contains(err.Error(), "add failed") || !strings.Contains(err.Error(), "unverified") {
		t.Fatalf("addFailed() error = %v, want the original error and the path as unverified", err)
	}
}

// A new instance has made nothing yet, so whatever is at its planned path is not its
// own: Setup refuses it and removes nothing, and Undo has nothing to undo.
func TestSetupNew_RefusesAnOccupiedPath(t *testing.T) {
	for _, existingBranch := range []bool{false, true} {
		repoPath, worktreeDir := newTestRepo(t)
		mustRunGit(t, repoPath, "branch", "asked")

		// A directory git knows nothing about.
		occupied := filepath.Join(worktreeDir, "occupied")
		keep := filepath.Join(occupied, "work.txt")
		if err := os.MkdirAll(occupied, 0755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(keep, []byte("someone's work\n"), 0644); err != nil {
			t.Fatalf("write: %v", err)
		}
		// Another worktree, registered at the path, with uncommitted work in it.
		other := filepath.Join(worktreeDir, "other")
		mustRunGit(t, repoPath, "worktree", "add", "-b", "other", other)
		otherKeep := filepath.Join(other, "work.txt")
		if err := os.WriteFile(otherKeep, []byte("someone's work\n"), 0644); err != nil {
			t.Fatalf("write: %v", err)
		}
		// A registered worktree whose directory is gone.
		stale := filepath.Join(worktreeDir, "stale")
		mustRunGit(t, repoPath, "worktree", "add", "-b", "stale", stale)
		if err := os.RemoveAll(stale); err != nil {
			t.Fatalf("remove: %v", err)
		}
		before := mustRunGit(t, repoPath, "worktree", "list", "--porcelain")

		for _, path := range []string{occupied, other, stale} {
			g := &GitWorktree{repoPath: repoPath, worktreePath: path, branchName: "fresh"}
			if existingBranch {
				g.branchName, g.isExistingBranch = "asked", true
			}
			if err := g.SetupNew(); !errors.Is(err, ErrWorktreePathTaken) {
				t.Fatalf("SetupNew() at %s error = %v, want ErrWorktreePathTaken", path, err)
			}
			if err := g.Undo(); err != nil {
				t.Fatalf("Undo() error = %v", err)
			}
		}
		for _, path := range []string{keep, otherKeep} {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("%s was removed: %v", path, err)
			}
		}
		if after := mustRunGit(t, repoPath, "worktree", "list", "--porcelain"); after != before {
			t.Fatalf("registered worktrees changed:\n%s\nwant:\n%s", after, before)
		}
		if hasBranch(repoPath, "fresh") {
			t.Fatal("a branch was made for a refused path")
		}
	}
}

// `git worktree add` exits non-zero when the post-checkout hook does, after it has
// registered the worktree and made its directory. Setup removes that worktree, and
// Undo then removes the branch.
func TestSetupNew_RemovesTheWorktreeOfAFailedAdd(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)
	hook := filepath.Join(repoPath, ".git", "hooks", "post-checkout")
	if err := os.MkdirAll(filepath.Dir(hook), 0755); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatalf("write hook: %v", err)
	}
	before := mustRunGit(t, repoPath, "worktree", "list", "--porcelain")

	g := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "hooked"), branchName: "hooked"}
	err := g.SetupNew()
	if err == nil {
		t.Skip("this git does not fail `worktree add` on a failing post-checkout hook")
	}
	if strings.Contains(err.Error(), "left behind") {
		t.Fatalf("SetupNew() error = %v, want the worktree removed", err)
	}
	if _, statErr := os.Stat(g.worktreePath); !os.IsNotExist(statErr) {
		t.Fatalf("the worktree of the failed add is still there, err = %v", statErr)
	}
	if after := mustRunGit(t, repoPath, "worktree", "list", "--porcelain"); after != before {
		t.Fatalf("the worktree of the failed add is still registered:\n%s", after)
	}
	if err := g.Undo(); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	if hasBranch(repoPath, "hooked") {
		t.Fatal("the branch Setup created was not removed")
	}
}

// A requested branch that was only on the remote gets a local copy. Undo removes the
// worktree, keeps the branch (it was asked for), and names it as kept.
func TestUndo_NamesALocalBranchMadeFromTheRemote(t *testing.T) {
	repoPath, worktreeDir := newTestRepo(t)
	mustRunGit(t, repoPath, "update-ref", "refs/remotes/origin/remote-only", "HEAD")

	g := &GitWorktree{repoPath: repoPath, worktreePath: filepath.Join(worktreeDir, "remote-only"), branchName: "remote-only", isExistingBranch: true}
	if err := g.SetupNew(); err != nil {
		t.Fatalf("SetupNew() error = %v", err)
	}
	err := g.Undo()
	if err == nil || !strings.Contains(err.Error(), "branch remote-only: kept") {
		t.Fatalf("Undo() error = %v, want the kept branch named", err)
	}
	if _, statErr := os.Stat(g.worktreePath); !os.IsNotExist(statErr) {
		t.Fatalf("worktree still exists, err = %v", statErr)
	}
	if !hasBranch(repoPath, "remote-only") {
		t.Fatal("a requested branch was deleted")
	}
}
