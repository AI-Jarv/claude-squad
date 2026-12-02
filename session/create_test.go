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
	cmds []string
	ptys []*os.File

	// failNewSession and failAttach make that pty start fail; failKill makes
	// kill-session fail. goneAtAttach ends every session when the attach fails, as
	// when the program in it has exited. onNewSession runs just before a session is
	// made.
	failNewSession, failAttach, failKill, goneAtAttach bool
	onNewSession                                       func()
}

func newFakeTmux(t *testing.T) *fakeTmux {
	return &fakeTmux{t: t, live: map[string]bool{}}
}

// session returns a TmuxSession for title that talks to this fake.
func (f *fakeTmux) session(title, program string) *tmux.TmuxSession {
	return tmux.NewTmuxSessionWithDeps(title, program, f, cmd_test.MockCmdExec{
		RunFunc:    f.run,
		OutputFunc: func(*exec.Cmd) ([]byte, error) { return []byte("output"), nil },
	})
}

func (f *fakeTmux) run(cmd *exec.Cmd) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, strings.Join(cmd.Args, " "))
	switch cmd.Args[1] {
	case "has-session":
		if !f.live[strings.TrimPrefix(cmd.Args[2], "-t=")] {
			return fmt.Errorf("can't find session")
		}
	case "kill-session":
		// Only an exact target is honoured, so a test fails if a plain name is used.
		name := strings.TrimPrefix(cmd.Args[3], "=")
		if f.failKill || name == cmd.Args[3] || !f.live[name] {
			return fmt.Errorf("kill-session failed")
		}
		delete(f.live, name)
	}
	return nil
}

// Start is the pty factory: new-session and attach-session come through here.
func (f *fakeTmux) Start(cmd *exec.Cmd) (*os.File, error) {
	if cmd.Args[1] == "new-session" && f.onNewSession != nil {
		f.onNewSession()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, strings.Join(cmd.Args, " "))
	switch cmd.Args[1] {
	case "new-session":
		if f.failNewSession {
			return nil, fmt.Errorf("new-session failed")
		}
		f.live[cmd.Args[4]] = true
	case "attach-session":
		if f.failAttach {
			if f.goneAtAttach {
				f.live = map[string]bool{}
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

		assert.Equal(t, []string{"tmux kill-session -t =claudesquad_doomed"}, f.issued("kill-session"))
		assert.False(t, branchExists(repo, instance.Branch))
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
		// Another writer kills the reservation and creates its own "x". From then on
		// the session named for "x" stands for that instance's.
		f.onNewSession = func() {
			other := secondStorage(t)
			require.NoError(t, other.DeleteInstance("x"))
			require.NoError(t, other.InsertInstanceData(InstanceData{Title: "x", CreatedAt: instance.CreatedAt.Add(time.Second)}, 10))
		}

		err := StartNewInstance(s, instance, 10)
		require.ErrorIs(t, err, ErrInstanceReplaced)
		assert.Contains(t, err.Error(), "tmux session claudesquad_x was left alone")
		assert.NotContains(t, err.Error(), "left behind")

		assert.Empty(t, f.issued("kill-session"), "a session that may be another instance's must not be killed")
		assert.Equal(t, []string{"claudesquad_x"}, f.liveSessions())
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

		assert.Len(t, f.issued("kill-session"), 1)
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
// cannot be resumed, and it can be killed.
func TestALeftoverReservationCanBeKilledNotResumed(t *testing.T) {
	realStorage(t)
	writeStateFileDirectly(t, InstanceData{Title: "left", Status: Paused, Creating: true, CreatedAt: time.Now()})
	s := secondStorage(t)

	instances, err := s.LoadInstances()
	require.NoError(t, err)
	require.Len(t, instances, 1)
	assert.ErrorIs(t, s.Refresh(instances[0]), ErrInstanceCreating)
	assert.ErrorIs(t, instances[0].Resume(), ErrInstanceCreating)
	require.NoError(t, s.DeleteInstanceData(instances[0].ToInstanceData()))
	assert.Empty(t, titlesOnDisk(t))
}
