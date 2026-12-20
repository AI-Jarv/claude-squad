package git

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// linkedWorktree makes a repository with one commit and a linked worktree, the way agents
// have one, and returns a GitWorktree for it and the worktree's git directory.
func linkedWorktree(t *testing.T) (*GitWorktree, string) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "first")
	base := gitIn(t, repo, "rev-parse", "HEAD")
	wt := filepath.Join(root, "wt")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "agent", wt)
	gitDir := filepath.Join(repo, ".git", "worktrees", "wt")
	return &GitWorktree{repoPath: repo, worktreePath: wt, baseCommitSHA: base[:len(base)-1]}, gitDir
}

func TestDiffCountsUntrackedFilesWithoutTouchingTheIndex(t *testing.T) {
	g, gitDir := linkedWorktree(t)
	// A tracked change, a deletion of one line, and a new untracked file of 4 lines.
	if err := os.WriteFile(filepath.Join(g.worktreePath, "a.txt"), []byte("one\nthree\nfour\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.worktreePath, "new.txt"), []byte("a\nb\nc\nd\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	indexFile := filepath.Join(gitDir, "index")
	before, err := os.ReadFile(indexFile)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(indexFile)
	mtime := fi.ModTime()
	time.Sleep(20 * time.Millisecond)

	// +1 (four) +4 (new.txt), -1 (two)
	for name, stats := range map[string]*DiffStats{"Diff": g.Diff(), "DiffNumstat": g.DiffNumstat()} {
		if stats.Error != nil {
			t.Fatalf("%s: %v", name, stats.Error)
		}
		if stats.Added != 5 || stats.Removed != 1 {
			t.Errorf("%s: got +%d -%d, want +5 -1", name, stats.Added, stats.Removed)
		}
	}
	if d := g.Diff(); !bytes.Contains([]byte(d.Content), []byte("+++ b/new.txt")) {
		t.Errorf("full diff does not show the untracked file:\n%s", d.Content)
	}

	after, err := os.ReadFile(indexFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the worktree's index bytes changed")
	}
	fi, _ = os.Stat(indexFile)
	if !fi.ModTime().Equal(mtime) {
		t.Errorf("the worktree's index modification time changed: %v -> %v", mtime, fi.ModTime())
	}
	if _, err := os.Stat(indexFile + ".lock"); !os.IsNotExist(err) {
		t.Errorf("index.lock exists or could not be checked: %v", err)
	}
	// git status must still see new.txt as untracked: nothing was staged for real.
	if out := gitIn(t, g.worktreePath, "status", "--porcelain"); !bytes.Contains([]byte(out), []byte("?? new.txt")) {
		t.Errorf("new.txt was staged by the dashboard:\n%s", out)
	}
}

func TestDiffLeavesNoTemporaryIndexBehind(t *testing.T) {
	g, _ := linkedWorktree(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if s := g.DiffNumstat(); s.Error != nil {
		t.Fatal(s.Error)
	}
	left, _ := os.ReadDir(tmp)
	if len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

func TestDiffWhileAnotherGitProcessHoldsTheIndexLock(t *testing.T) {
	g, gitDir := linkedWorktree(t)
	if err := os.WriteFile(filepath.Join(g.worktreePath, "new.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(gitDir, "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s := g.DiffNumstat()
	if s.Error != nil || s.Added != 1 {
		t.Errorf("a held index.lock must not stop a count: %+v", s)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the dashboard removed someone else's lock: %v", err)
	}
}
