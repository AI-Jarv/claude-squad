package git

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// DiffStats holds statistics about the changes in a diff
type DiffStats struct {
	// Content is the full diff content
	Content string
	// Added is the number of added lines
	Added int
	// Removed is the number of removed lines
	Removed int
	// Error holds any error that occurred during diff computation
	// This allows propagating setup errors (like missing base commit) without breaking the flow
	Error error
}

func (d *DiffStats) IsEmpty() bool {
	return d.Added == 0 && d.Removed == 0 && d.Content == ""
}

// Diff returns the git diff between the worktree and the base branch along with statistics
func (g *GitWorktree) Diff() *DiffStats {
	stats := &DiffStats{}

	content, err := g.readOnlyDiff("--no-pager", "diff", g.GetBaseCommitSHA())
	if err != nil {
		stats.Error = err
		return stats
	}
	lines := strings.Split(content, "\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			stats.Added++
		} else if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
			stats.Removed++
		}
	}
	stats.Content = content

	return stats
}

// DiffNumstat returns the added/removed line counts between the worktree and the
// base branch without loading the full diff content into memory. Use this when
// only the summary counts are needed (e.g. for unselected instances in the list).
func (g *GitWorktree) DiffNumstat() *DiffStats {
	stats := &DiffStats{}

	out, err := g.readOnlyDiff("--no-pager", "diff", "--numstat", g.GetBaseCommitSHA())
	if err != nil {
		stats.Error = err
		return stats
	}

	stats.Added, stats.Removed = parseNumstat(out)
	return stats
}

// parseNumstat sums the added/removed columns from `git diff --numstat` output.
// Each line is formatted as <added>\t<removed>\t<path>. Binary files report
// "-\t-\t<path>" and are ignored for line totals.
func parseNumstat(out string) (added int, removed int) {
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) < 2 {
			continue
		}
		a, aerr := strconv.Atoi(fields[0])
		r, rerr := strconv.Atoi(fields[1])
		if aerr != nil || rerr != nil {
			continue
		}
		added += a
		removed += r
	}
	return added, removed
}

// readOnlyDiff runs `git add -N .` followed by `git <diffArgs...>` against a throwaway copy
// of the worktree's index, so untracked files still show up in the diff (intent to add)
// while the worktree's own index and index.lock are never written or created. The agent
// in the worktree commits and merges at the same time; a dashboard that takes index.lock
// makes those fail with "another git process is running".
//
// GIT_OPTIONAL_LOCKS=0 is set as well, so git's opportunistic index refresh cannot take a
// lock either.
func (g *GitWorktree) readOnlyDiff(diffArgs ...string) (string, error) {
	tmp, err := g.copyIndex()
	if err != nil {
		return "", err
	}
	defer func() {
		os.Remove(tmp)
		os.Remove(tmp + ".lock")
	}()
	env := append(os.Environ(), "GIT_INDEX_FILE="+tmp, "GIT_OPTIONAL_LOCKS=0")
	if _, err := runGitEnv(env, g.worktreePath, "add", "-N", "."); err != nil {
		return "", err
	}
	return runGitEnv(env, g.worktreePath, diffArgs...)
}

func runGitEnv(env []string, path string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", path}, args...)...)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git command failed: %s (%w)", output, err)
	}
	return string(output), nil
}

// indexPath finds the worktree's index file without starting git. In a linked worktree
// .git is a file reading "gitdir: <path>", and the index sits in that directory.
func (g *GitWorktree) indexPath() (string, error) {
	dotGit := filepath.Join(g.worktreePath, ".git")
	fi, err := os.Stat(dotGit)
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return filepath.Join(dotGit, "index"), nil
	}
	b, err := os.ReadFile(dotGit)
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return "", fmt.Errorf("unexpected .git file in %s", g.worktreePath)
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(g.worktreePath, dir)
	}
	return filepath.Join(dir, "index"), nil
}

// copyIndex copies the worktree's index to a new temporary file and returns its path.
// Git replaces the index by renaming a finished file over it, so a read never sees half
// of a write. A worktree with no index yet gets an empty one.
func (g *GitWorktree) copyIndex() (string, error) {
	src, err := g.indexPath()
	if err != nil {
		return "", err
	}
	out, err := os.CreateTemp("", "claudesquad-index-*")
	if err != nil {
		return "", err
	}
	name := out.Name()
	in, err := os.Open(src)
	if err == nil {
		_, err = io.Copy(out, in)
		in.Close()
	} else if os.IsNotExist(err) {
		// No index yet: leave the name free so git starts an empty one there.
		out.Close()
		os.Remove(name)
		return name, nil
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}
