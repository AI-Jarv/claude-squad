package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"claude-squad/cmd/cmd_test"
	"claude-squad/session/git"
	"claude-squad/session/tmux"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTmux stands in for the tmux server: it keeps the set of live sessions and a log
// of every tmux command, whether run through the executor or started in a pty. No
// real tmux is involved.
type fakeTmux struct {
	t *testing.T

	mu   sync.Mutex
	live map[string]bool
	// ids holds the id of each live session ("$1"). An id is never given twice.
	ids    map[string]string
	lastID int
	cmds   []string
	ptys   []*os.File
	// restarts counts the times the server was restarted (see restart).
	restarts int

	// failNewSession and failAttach make that pty start fail; failKill makes
	// kill-session fail. goneAtAttach ends every session when the attach fails, as
	// when the program in it has exited. noID makes new-session print no id.
	// onNewSession runs just before a session is made, onAttach just before the
	// creator attaches to the one it made.
	failNewSession, failAttach, failKill, goneAtAttach, noID bool
	onNewSession, onAttach                                   func()
}

func newFakeTmux(t *testing.T) *fakeTmux {
	return &fakeTmux{t: t, live: map[string]bool{}, ids: map[string]string{}}
}

// session returns a TmuxSession for title that talks to this fake.
func (f *fakeTmux) session(title, program string) *tmux.TmuxSession {
	return tmux.NewTmuxSessionWithDeps(title, program, f, cmd_test.MockCmdExec{
		RunFunc:    f.run,
		OutputFunc: f.output,
	})
}

func (f *fakeTmux) output(cmd *exec.Cmd) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, strings.Join(cmd.Args, " "))
	if cmd.Args[1] == "display-message" {
		// display-message -p -t <id> "#{pid} #{start_time}" names the server the id is on.
		if _, ok := f.named(cmd.Args[4]); !ok {
			return nil, fmt.Errorf("can't find session")
		}
		return []byte(f.serverID() + "\n"), nil
	}
	return []byte("output"), nil
}

// serverID is what #{pid} #{start_time} gives on this fake server.
func (f *fakeTmux) serverID() string { return fmt.Sprintf("4242 %d", 1000+f.restarts) }

// restart ends the server and starts another: every session is gone, and ids count
// from $1 again, as on a new tmux server.
func (f *fakeTmux) restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts++
	f.live, f.ids, f.lastID = map[string]bool{}, map[string]string{}, 0
}

// addSession makes a session of that name with a new id, as any tmux user can. If
// one is live under the name it is replaced: killed, and the name taken again.
func (f *fakeTmux) addSession(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastID++
	f.live[name] = true
	f.ids[name] = fmt.Sprintf("$%d", f.lastID)
}

// named returns the live session an id or an exact "=name" target stands for.
func (f *fakeTmux) named(target string) (string, bool) {
	if strings.HasPrefix(target, "$") {
		for name, id := range f.ids {
			if id == target && f.live[name] {
				return name, true
			}
		}
		return "", false
	}
	// Only an exact target is honoured, so a test fails if a plain name is used.
	name := strings.TrimPrefix(target, "=")
	return name, name != target && f.live[name]
}

func (f *fakeTmux) run(cmd *exec.Cmd) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, strings.Join(cmd.Args, " "))
	switch cmd.Args[1] {
	case "has-session":
		if cmd.Args[2] == "-t" {
			if _, ok := f.named(cmd.Args[3]); !ok {
				return fmt.Errorf("can't find session")
			}
		} else if !f.live[strings.TrimPrefix(cmd.Args[2], "-t=")] {
			return fmt.Errorf("can't find session")
		}
	case "kill-session":
		name, ok := f.named(cmd.Args[3])
		if f.failKill || !ok {
			return fmt.Errorf("kill-session failed")
		}
		delete(f.live, name)
		delete(f.ids, name)
	}
	return nil
}

// Start is the pty factory: new-session and attach-session come through here.
func (f *fakeTmux) Start(cmd *exec.Cmd) (*os.File, error) {
	if cmd.Args[1] == "new-session" && f.onNewSession != nil {
		f.onNewSession()
	}
	if cmd.Args[1] == "attach-session" && f.onAttach != nil {
		f.onAttach()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, strings.Join(cmd.Args, " "))
	switch cmd.Args[1] {
	case "new-session":
		if f.failNewSession {
			return nil, fmt.Errorf("new-session failed")
		}
		f.lastID++
		f.live[cmd.Args[4]] = true
		f.ids[cmd.Args[4]] = fmt.Sprintf("$%d", f.lastID)
		// new-session -P prints the id of the session it made.
		if !f.noID && cmd.Stdout != nil {
			fmt.Fprintln(cmd.Stdout, f.ids[cmd.Args[4]]+" "+f.serverID())
		}
	case "attach-session":
		if f.failAttach {
			if f.goneAtAttach {
				f.live, f.ids = map[string]bool{}, map[string]string{}
			}
			return nil, fmt.Errorf("attach failed")
		}
	}
	pty, err := os.OpenFile(filepath.Join(f.t.TempDir(), "pty"), os.O_CREATE|os.O_RDWR, 0644)
	if err == nil {
		f.ptys = append(f.ptys, pty)
	}
	return pty, err
}

func (f *fakeTmux) Close() {}

// issued returns the logged commands that contain sub.
func (f *fakeTmux) issued(sub string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.cmds {
		if strings.Contains(c, sub) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeTmux) liveSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for name := range f.live {
		out = append(out, name)
	}
	return out
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// newRepo makes a temporary repository with one commit. Call it after realStorage,
// which points HOME (and so the worktree directory) at a temporary directory.
func newRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	out, err := exec.Command("git", "init", repo).CombinedOutput()
	require.NoError(t, err, "git init: %s", out)
	gitOut(t, repo, "config", "user.name", "Test User")
	gitOut(t, repo, "config", "user.email", "test@example.com")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0644))
	gitOut(t, repo, "add", "README.md")
	gitOut(t, repo, "commit", "-m", "initial")
	return repo
}

func branchExists(repo, branch string) bool {
	return exec.Command("git", "-C", repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
}

// worktreeCount is the number of worktrees git knows for repo, the main one included.
func worktreeCount(t *testing.T, repo string) int {
	t.Helper()
	return strings.Count(gitOut(t, repo, "worktree", "list", "--porcelain"), "worktree ")
}

// newInstanceFor returns an unstarted instance whose tmux session is the fake's.
func newInstanceFor(t *testing.T, f *fakeTmux, opts InstanceOptions) *Instance {
	t.Helper()
	if opts.Program == "" {
		opts.Program = "claude"
	}
	instance, err := NewInstance(opts)
	require.NoError(t, err)
	instance.SetTmuxSession(f.session(opts.Title, opts.Program))
	return instance
}

// plannedBranch is the branch a new instance with this title would create.
func plannedBranch(t *testing.T, repo, title string) string {
	t.Helper()
	probe, err := NewInstance(InstanceOptions{Title: title, Path: repo})
	require.NoError(t, err)
	require.NoError(t, probe.planWorktree())
	return probe.Branch
}

// requireNothingLeft asserts a failed creation left no worktree, tmux session or
// stored entry behind.
func requireNothingLeft(t *testing.T, f *fakeTmux, repo string, instance *Instance) {
	t.Helper()
	assert.Empty(t, titlesOnDisk(t), "the reserved entry must be removed")
	assert.Empty(t, f.liveSessions(), "no tmux session may be left")
	assert.Equal(t, 1, worktreeCount(t, repo), "no worktree may be left registered")
	assert.NoDirExists(t, instance.GetWorktreePath())
	assert.False(t, instance.Started())
}

func TestStartNewInstanceStoresTheRealState(t *testing.T) {
	s := realStorage(t)
	repo := newRepo(t)
	f := newFakeTmux(t)
	instance := newInstanceFor(t, f, InstanceOptions{Title: "agent", Path: repo})

	// While the instance is being started, the list holds the reservation: a paused
	// entry with the planned branch, which no reader starts or attaches to, and
	// which does not let anyone delete the branch.
	var reserved InstanceData
	f.onNewSession = func() { reserved = rowsOnDisk(t)["agent"] }

	require.NoError(t, StartNewInstance(s, instance, 10))

	assert.Equal(t, Paused, reserved.Status)
	assert.Equal(t, instance.Branch, reserved.Worktree.BranchName)
	assert.True(t, reserved.Worktree.IsExistingBranch)

	stored := rowsOnDisk(t)["agent"]
	assert.Equal(t, Running, stored.Status)
	assert.Equal(t, instance.GetWorktreePath(), stored.Worktree.WorktreePath)
	assert.False(t, stored.Worktree.IsExistingBranch)
	assert.Equal(t, gitOut(t, repo, "rev-parse", "HEAD"), stored.Worktree.BaseCommitSHA)
	assert.True(t, stored.CreatedAt.Equal(instance.CreatedAt))

	assert.True(t, instance.Started())
	assert.True(t, branchExists(repo, instance.Branch))
	assert.DirExists(t, instance.GetWorktreePath())
	assert.Equal(t, []string{"claudesquad_agent"}, f.liveSessions())

	// The dashboard saves again after a start; that must change nothing.
	require.NoError(t, s.SyncInstances([]*Instance{instance}))
	assert.Equal(t, []string{"agent"}, titlesOnDisk(t))
}

func TestStartNewInstanceRefusesAnExistingBranch(t *testing.T) {
	t.Run("a branch of the generated name is refused and survives", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		branch := plannedBranch(t, repo, "taken")
		gitOut(t, repo, "branch", branch)
		before := gitOut(t, repo, "rev-parse", branch)

		f := newFakeTmux(t)
		instance := newInstanceFor(t, f, InstanceOptions{Title: "taken", Path: repo})
		err := StartNewInstance(s, instance, 10)

		require.ErrorIs(t, err, git.ErrBranchExists)
		assert.Contains(t, err.Error(), branch)
		assert.True(t, branchExists(repo, branch), "the pre-existing branch must still exist")
		assert.Equal(t, before, gitOut(t, repo, "rev-parse", branch))
		assert.Empty(t, f.issued("new-session"))
		requireNothingLeft(t, f, repo, instance)
	})

	t.Run("asked for by name, an existing branch is used and never deleted", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		gitOut(t, repo, "branch", "feature/keep")

		f := newFakeTmux(t)
		instance := newInstanceFor(t, f, InstanceOptions{Title: "keeper", Path: repo, Branch: "feature/keep"})
		require.NoError(t, StartNewInstance(s, instance, 10))
		assert.Equal(t, "feature/keep", instance.Branch)
		assert.True(t, rowsOnDisk(t)["keeper"].Worktree.IsExistingBranch)

		require.NoError(t, instance.Kill())
		assert.True(t, branchExists(repo, "feature/keep"), "killing the instance must not delete the branch")
		assert.NoDirExists(t, instance.GetWorktreePath())
	})

	t.Run("a failed start on an existing branch removes the worktree, not the branch", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		gitOut(t, repo, "branch", "feature/keep")

		f := newFakeTmux(t)
		f.failNewSession = true
		instance := newInstanceFor(t, f, InstanceOptions{Title: "keeper", Path: repo, Branch: "feature/keep"})
		require.Error(t, StartNewInstance(s, instance, 10))

		assert.True(t, branchExists(repo, "feature/keep"))
		requireNothingLeft(t, f, repo, instance)
	})
}

// The tmux server restarts after the creator made its session, and the new server
// gives the same id ($1) to a session of someone else. The rollback must not kill it:
// the session it made died with the old server.
func TestRollbackDoesNotKillAnIdOfARestartedServer(t *testing.T) {
	s := realStorage(t)
	repo := newRepo(t)
	f := newFakeTmux(t)
	instance := newInstanceFor(t, f, InstanceOptions{Title: "restarted", Path: repo})
	f.failAttach = true
	f.onAttach = func() {
		f.restart()
		f.addSession("claudesquad_other")
	}

	err := StartNewInstance(s, instance, 10)
	require.Error(t, err)
	assert.Equal(t, "$1", f.ids["claudesquad_other"], "the other session has the id the creator's session had")
	assert.Empty(t, f.issued("kill-session"), "an id of another server is not killed")
	assert.Equal(t, []string{"claudesquad_other"}, f.liveSessions())
	assert.NotContains(t, err.Error(), "left behind")
	assert.False(t, branchExists(repo, instance.Branch))
	assert.NoDirExists(t, instance.GetWorktreePath())
}

func TestAFailedStartLeavesNothingBehind(t *testing.T) {
	t.Run("tmux fails after the worktree is made", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		f := newFakeTmux(t)
		f.failNewSession = true
		instance := newInstanceFor(t, f, InstanceOptions{Title: "doomed", Path: repo})

		// The worktree and branch exist by the time tmux is asked for a session.
		var madeWorktree, madeBranch bool
		f.onNewSession = func() {
			_, statErr := os.Stat(instance.GetWorktreePath())
			madeWorktree = statErr == nil
			madeBranch = branchExists(repo, instance.Branch)
		}

		err := StartNewInstance(s, instance, 10)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "left behind")
		assert.True(t, madeWorktree, "the test must fail after the worktree is made")
		assert.True(t, madeBranch)

		assert.False(t, branchExists(repo, instance.Branch), "the branch this start created must be removed")
		assert.Empty(t, f.issued("kill-session"), "no session was made, so none may be killed")
		requireNothingLeft(t, f, repo, instance)
	})

	t.Run("attaching fails after the session is made", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		f := newFakeTmux(t)
		f.failAttach = true
		instance := newInstanceFor(t, f, InstanceOptions{Title: "doomed", Path: repo})

		require.Error(t, StartNewInstance(s, instance, 10))

		assert.Equal(t, []string{"tmux kill-session -t $1"}, f.issued("kill-session"),
			"the creator kills the session it made by its id, never by name")
		assert.False(t, branchExists(repo, instance.Branch))
		requireNothingLeft(t, f, repo, instance)
	})

	t.Run("a session whose id is not known is not killed, and is named", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		f := newFakeTmux(t)
		f.failAttach = true
		f.noID = true
		instance := newInstanceFor(t, f, InstanceOptions{Title: "anon", Path: repo})

		err := StartNewInstance(s, instance, 10)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "left behind: tmux session claudesquad_anon: not killed")
		assert.Empty(t, f.issued("kill-session"))
		assert.Equal(t, []string{"claudesquad_anon"}, f.liveSessions())
		assert.False(t, branchExists(repo, instance.Branch))
		assert.NoDirExists(t, instance.GetWorktreePath())
		assert.Empty(t, titlesOnDisk(t))
	})

	// The name is not proof: between the creator's new-session and its rollback its
	// session can be killed and the name taken by a session that is not its own.
	t.Run("a session that took the name during the start is not killed", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		f := newFakeTmux(t)
		instance := newInstanceFor(t, f, InstanceOptions{Title: "taken", Path: repo})
		f.onAttach = func() {
			require.NoError(t, secondStorage(t).DeleteInstance("taken"))
			f.addSession("claudesquad_taken")
		}

		err := StartNewInstance(s, instance, 10)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "removed from the list")
		assert.NotContains(t, err.Error(), "left behind")

		assert.Equal(t, []string{"tmux kill-session -t $1"}, f.issued("kill-session"))
		assert.Equal(t, []string{"claudesquad_taken"}, f.liveSessions(), "the other session must survive")
		assert.Equal(t, "$2", f.ids["claudesquad_taken"])
		assert.False(t, branchExists(repo, instance.Branch))
		assert.Equal(t, 1, worktreeCount(t, repo))
		assert.NoDirExists(t, instance.GetWorktreePath())
		assert.False(t, instance.Started())
	})

	t.Run("a requested branch made from the remote is kept, and named", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		gitOut(t, repo, "update-ref", "refs/remotes/origin/remote-only", "HEAD")
		f := newFakeTmux(t)
		f.failNewSession = true
		instance := newInstanceFor(t, f, InstanceOptions{Title: "tracking", Path: repo, Branch: "remote-only"})

		err := StartNewInstance(s, instance, 10)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "left behind: branch remote-only: kept")
		assert.True(t, branchExists(repo, "remote-only"), "a requested branch is never deleted")
		requireNothingLeft(t, f, repo, instance)
	})

	t.Run("a rollback that fails says what is left behind", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		f := newFakeTmux(t)
		f.failAttach = true
		f.failKill = true
		instance := newInstanceFor(t, f, InstanceOptions{Title: "stuck", Path: repo})

		err := StartNewInstance(s, instance, 10)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "left behind: tmux session claudesquad_stuck")
		// What could be removed was removed.
		assert.False(t, branchExists(repo, instance.Branch))
		assert.NoDirExists(t, instance.GetWorktreePath())
		assert.Empty(t, titlesOnDisk(t))
	})

	t.Run("a session that is already gone is not reported as left behind", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		f := newFakeTmux(t)
		f.failAttach = true
		f.goneAtAttach = true
		instance := newInstanceFor(t, f, InstanceOptions{Title: "exited", Path: repo})

		err := StartNewInstance(s, instance, 10)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "left behind")
		assert.False(t, branchExists(repo, instance.Branch))
		requireNothingLeft(t, f, repo, instance)
	})

	t.Run("the entry is replaced by another instance during the start", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		f := newFakeTmux(t)
		instance := newInstanceFor(t, f, InstanceOptions{Title: "x", Path: repo})
		// Another writer removes the reservation and reserves its own "x". The
		// creator undoes what it made: its own session, by id, and nothing by name.
		f.onNewSession = func() {
			other := secondStorage(t)
			require.NoError(t, other.DeleteInstance("x"))
			require.NoError(t, other.InsertInstanceData(InstanceData{Title: "x", CreatedAt: instance.CreatedAt.Add(time.Second)}, 10))
		}

		err := StartNewInstance(s, instance, 10)
		require.ErrorIs(t, err, ErrInstanceReplaced)
		assert.NotContains(t, err.Error(), "left behind")

		assert.Equal(t, []string{"tmux kill-session -t $1"}, f.issued("kill-session"))
		assert.Empty(t, f.liveSessions())
		for _, pty := range f.ptys {
			_, statErr := pty.Stat()
			assert.Error(t, statErr, "the creator must let go of the session")
		}
		assert.Equal(t, []string{"x"}, titlesOnDisk(t), "the other instance's entry stays")
		assert.False(t, branchExists(repo, instance.Branch))
		assert.Equal(t, 1, worktreeCount(t, repo))
		assert.False(t, instance.Started())
	})

	t.Run("the entry is deleted by another writer during the start", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		f := newFakeTmux(t)
		instance := newInstanceFor(t, f, InstanceOptions{Title: "deleted", Path: repo})
		f.onNewSession = func() { require.NoError(t, secondStorage(t).DeleteInstance("deleted")) }

		err := StartNewInstance(s, instance, 10)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "removed from the list")

		assert.Equal(t, []string{"tmux kill-session -t $1"}, f.issued("kill-session"))
		assert.False(t, branchExists(repo, instance.Branch))
		requireNothingLeft(t, f, repo, instance)
	})
}

func TestStartNewInstanceRefusesATakenName(t *testing.T) {
	t.Run("two creators whose titles map to one tmux name: one wins", func(t *testing.T) {
		a := realStorage(t)
		b := secondStorage(t)
		repo := newRepo(t)
		require.Equal(t, tmux.SessionName("fix.bug"), tmux.SessionName("fix_bug"))

		f := newFakeTmux(t)
		first := newInstanceFor(t, f, InstanceOptions{Title: "fix.bug", Path: repo})
		second := newInstanceFor(t, f, InstanceOptions{Title: "fix_bug", Path: repo})

		errs := make([]error, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); errs[0] = StartNewInstance(a, first, 10) }()
		go func() { defer wg.Done(); errs[1] = StartNewInstance(b, second, 10) }()
		wg.Wait()

		winner, loser, loserErr := first, second, errs[1]
		if errs[0] != nil {
			winner, loser, loserErr = second, first, errs[0]
			require.NoError(t, errs[1], "exactly one creator must win")
		}
		require.ErrorIs(t, loserErr, ErrTitleExists)

		assert.Equal(t, []string{winner.Title}, titlesOnDisk(t))
		assert.True(t, winner.Started())
		assert.False(t, loser.Started())
		// The loser was refused before it made anything, and touched no session.
		assert.Len(t, f.issued("new-session"), 1)
		assert.Empty(t, f.issued("kill-session"))
		assert.Len(t, f.issued("attach-session"), 1)
		assert.Equal(t, 2, worktreeCount(t, repo))
		assert.NoDirExists(t, loser.GetWorktreePath())
	})

	t.Run("a stored title is refused, paused entries too", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		writeStateFileDirectly(t, InstanceData{Title: "my agent", Status: Paused})

		f := newFakeTmux(t)
		_, err := createInstance(s, CreateOptions{InstanceOptions: InstanceOptions{Title: "myagent", Path: repo, Program: "claude"}, Limit: 10}, f.session)
		require.ErrorIs(t, err, ErrTitleExists)
		assert.Empty(t, f.cmds, "a refused title must not reach tmux")
		assert.Equal(t, []string{"my agent"}, titlesOnDisk(t))
		assert.Equal(t, 1, worktreeCount(t, repo))
	})

	t.Run("a live tmux session with no stored entry is not adopted", func(t *testing.T) {
		s := realStorage(t)
		repo := newRepo(t)
		f := newFakeTmux(t)
		f.live["claudesquad_orphan"] = true
		instance := newInstanceFor(t, f, InstanceOptions{Title: "orphan", Path: repo})

		err := StartNewInstance(s, instance, 10)
		require.ErrorIs(t, err, ErrSessionExists)

		assert.Equal(t, []string{"claudesquad_orphan"}, f.liveSessions(), "the orphan must be left running")
		assert.Empty(t, f.issued("kill-session"))
		assert.Empty(t, f.issued("attach-session"))
		assert.Empty(t, titlesOnDisk(t), "the reservation must be removed")
		assert.Equal(t, 1, worktreeCount(t, repo))
		assert.False(t, branchExists(repo, instance.Branch))
	})
}

func TestStartNewInstanceEnforcesTheLimit(t *testing.T) {
	s := realStorage(t)
	repo := newRepo(t)
	writeStateFileDirectly(t, InstanceData{Title: "a", Status: Running}, InstanceData{Title: "b", Status: Paused})

	f := newFakeTmux(t)
	_, err := createInstance(s, CreateOptions{InstanceOptions: InstanceOptions{Title: "c", Path: repo, Program: "claude"}, Limit: 2}, f.session)
	require.ErrorIs(t, err, ErrInstanceLimit)
	assert.Empty(t, f.cmds, "a refusal at the limit must not reach tmux")
	assert.Equal(t, []string{"a", "b"}, titlesOnDisk(t))
	assert.Equal(t, 1, worktreeCount(t, repo))

	// One below the limit, the last slot is taken.
	require.NoError(t, StartNewInstance(s, newInstanceFor(t, f, InstanceOptions{Title: "c", Path: repo}), 3))
	assert.Equal(t, []string{"a", "b", "c"}, titlesOnDisk(t))
}

// A caller that is not the dashboard exits after creating an instance. Release lets
// go of the pty attached to the session without killing the session.
func TestReleaseDoesNotKillTheSession(t *testing.T) {
	s := realStorage(t)
	repo := newRepo(t)
	f := newFakeTmux(t)
	instance := newInstanceFor(t, f, InstanceOptions{Title: "kept", Path: repo})
	require.NoError(t, StartNewInstance(s, instance, 10))

	require.NoError(t, instance.Release())
	require.NoError(t, instance.Release(), "releasing twice is harmless")

	assert.Empty(t, f.issued("kill-session"))
	assert.Equal(t, []string{"claudesquad_kept"}, f.liveSessions())
	// Both ptys are closed: the one new-session ran in, and the attached one.
	require.Len(t, f.ptys, 2)
	for _, pty := range f.ptys {
		_, err := pty.Stat()
		assert.Error(t, err, "pty must be closed")
	}
	assert.Equal(t, Running, rowsOnDisk(t)["kept"].Status)
	assert.DirExists(t, instance.GetWorktreePath())
}

func TestCreateInstanceReturnsAStartedInstance(t *testing.T) {
	s := realStorage(t)
	repo := newRepo(t)
	f := newFakeTmux(t)

	instance, err := createInstance(s, CreateOptions{
		InstanceOptions: InstanceOptions{Title: "made", Path: repo, Program: "aider --model x", AutoYes: true},
		Limit:           10,
	}, f.session)
	require.NoError(t, err)

	assert.True(t, instance.Started())
	assert.True(t, instance.AutoYes)
	stored := rowsOnDisk(t)["made"]
	assert.Equal(t, Running, stored.Status)
	assert.False(t, stored.Creating)
	assert.True(t, stored.AutoYes)
	assert.Equal(t, "aider --model x", stored.Program, "the program is taken as given")
	assert.Equal(t, []string{"claudesquad_made"}, f.liveSessions())
}

// A process that loads the list while an instance is being created gets the
// reservation: paused, and with a worktree that says the branch is not the
// instance's. It must not keep that copy for good, or its later kill would leave the
// branch the instance created.
func TestAReaderOfAReservationTakesTheRealState(t *testing.T) {
	s := realStorage(t)
	repo := newRepo(t)
	f := newFakeTmux(t)
	instance := newInstanceFor(t, f, InstanceOptions{Title: "agent", Path: repo})

	var reader *Storage
	var loaded *Instance
	f.onNewSession = func() {
		reader = secondStorage(t)
		instances, err := reader.LoadInstances()
		require.NoError(t, err)
		require.Len(t, instances, 1)
		loaded = instances[0]
		loaded.SetTmuxSession(f.session("agent", "claude"))

		// While the creator is at work the entry cannot be resumed.
		assert.True(t, loaded.Creating())
		assert.True(t, loaded.Paused())
		assert.ErrorIs(t, loaded.Resume(), ErrInstanceCreating)
		assert.ErrorIs(t, reader.Refresh(loaded), ErrInstanceCreating)
		assert.True(t, rowsOnDisk(t)["agent"].Creating)
	}
	require.NoError(t, StartNewInstance(s, instance, 10))
	require.NotNil(t, loaded)
	assert.False(t, rowsOnDisk(t)["agent"].Creating)

	// The reader's save does not put the reservation back.
	require.NoError(t, reader.SyncInstances([]*Instance{loaded}))
	assert.Equal(t, Running, rowsOnDisk(t)["agent"].Status)
	assert.False(t, rowsOnDisk(t)["agent"].Creating)

	require.NoError(t, reader.Refresh(loaded))
	assert.False(t, loaded.Creating())
	assert.False(t, loaded.Paused())
	assert.Equal(t, instance.GetWorktreePath(), loaded.GetWorktreePath())
	require.NoError(t, reader.SyncInstances([]*Instance{loaded}))
	stored := rowsOnDisk(t)["agent"]
	assert.False(t, stored.Creating)
	assert.False(t, stored.Worktree.IsExistingBranch)
	assert.NotEmpty(t, stored.Worktree.BaseCommitSHA)

	// Killed from the reader, the instance's own branch goes with it.
	require.NoError(t, reader.DeleteInstanceData(loaded.ToInstanceData()))
	require.NoError(t, loaded.Kill())
	assert.False(t, branchExists(repo, instance.Branch), "the branch the instance created must be removed")
	assert.NoDirExists(t, instance.GetWorktreePath())
	assert.Empty(t, f.liveSessions())
	assert.Empty(t, titlesOnDisk(t))
}

// What a creator that died part-way leaves is a reservation nobody will finish. It
// cannot be resumed, and it can be killed. Killing it removes its entry only: the
// process that loaded it made nothing, and a session, worktree or branch under its
// names may be someone else's (an orphan session the creator refused, for one).
func TestALeftoverReservationCanBeKilledNotResumed(t *testing.T) {
	realStorage(t)
	repo := newRepo(t)
	gitOut(t, repo, "branch", "left-branch")
	worktree := filepath.Join(t.TempDir(), "left-worktree")
	require.NoError(t, os.MkdirAll(worktree, 0755))
	writeStateFileDirectly(t, InstanceData{
		Title: "left", Status: Paused, Creating: true, CreatedAt: time.Now(), Branch: "left-branch",
		Worktree: GitWorktreeData{RepoPath: repo, WorktreePath: worktree, BranchName: "left-branch"},
	})
	s := secondStorage(t)

	instances, err := s.LoadInstances()
	require.NoError(t, err)
	require.Len(t, instances, 1)
	loaded := instances[0]
	f := newFakeTmux(t)
	f.addSession("claudesquad_left")
	loaded.SetTmuxSession(f.session("left", "claude"))

	assert.ErrorIs(t, s.Refresh(loaded), ErrInstanceCreating)
	assert.ErrorIs(t, loaded.Resume(), ErrInstanceCreating)
	assert.Equal(t, "tmux session claudesquad_left, worktree "+worktree+", branch left-branch", loaded.ReservedNames())

	require.NoError(t, s.DeleteReservation(loaded.ToInstanceData()))
	require.NoError(t, loaded.Kill())
	assert.Empty(t, titlesOnDisk(t))
	assert.Empty(t, f.issued("kill-session"), "a reservation's session is not this process's to kill")
	assert.Equal(t, []string{"claudesquad_left"}, f.liveSessions())
	assert.DirExists(t, worktree)
	assert.True(t, branchExists(repo, "left-branch"))
}

// DeleteReservation cancels a creation by identity, and only while it is one: an
// instance whose creator finished is not dropped from the list by a stale reader.
func TestDeleteReservationOnlyDeletesAReservation(t *testing.T) {
	s := realStorage(t)
	created := time.Now()
	held := InstanceData{Title: "x", Status: Paused, Creating: true, CreatedAt: created}

	writeStateFileDirectly(t, InstanceData{Title: "x", Status: Running, CreatedAt: created})
	assert.ErrorIs(t, s.DeleteReservation(held), ErrNotReservation)
	assert.Equal(t, []string{"x"}, titlesOnDisk(t))

	writeStateFileDirectly(t, InstanceData{Title: "x", Status: Paused, Creating: true, CreatedAt: created.Add(time.Second)})
	assert.ErrorIs(t, s.DeleteReservation(held), ErrInstanceReplaced)
	assert.Equal(t, []string{"x"}, titlesOnDisk(t))

	writeStateFileDirectly(t, held)
	require.NoError(t, s.DeleteReservation(held))
	assert.Empty(t, titlesOnDisk(t))
}

// CheckHeld tells a holder whether the stored entry is still its instance.
func TestCheckHeld(t *testing.T) {
	realStorage(t)
	created := time.Now()
	row := InstanceData{Title: "x", Status: Paused, CreatedAt: created}
	writeStateFileDirectly(t, row)
	s := secondStorage(t)
	instances, err := s.LoadInstances()
	require.NoError(t, err)
	require.Len(t, instances, 1)

	require.NoError(t, s.CheckHeld(instances[0]))

	row.CreatedAt = created.Add(time.Second)
	writeStateFileDirectly(t, row)
	assert.ErrorIs(t, s.CheckHeld(instances[0]), ErrInstanceReplaced)

	writeStateFileDirectly(t)
	assert.ErrorIs(t, s.CheckHeld(instances[0]), ErrInstanceNotFound)
	assert.Empty(t, titlesOnDisk(t), "a check writes nothing")
}
