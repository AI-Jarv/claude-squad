//go:build !windows

package tmux

import (
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// pipePtyFactory hands out the read end of a pipe as the "pty": a read on it blocks, as
// one on a real pty does, until the file is closed.
type pipePtyFactory struct {
	t     *testing.T
	count int
	files []*os.File
}

func (pf *pipePtyFactory) Start(cmd *exec.Cmd) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	pf.t.Cleanup(func() { w.Close(); r.Close() })
	pf.count++
	pf.files = append(pf.files, r)
	return r, nil
}

func (pf *pipePtyFactory) Close() {}

// Detach must stop the goroutines Attach started before it replaces the pty. If it
// restores first, the output copy sees the pty close while the detach is not yet
// marked as normal, and reports "Session terminated without detaching" for a detach
// the user asked for; and the window size monitor goes on resizing a pty that is
// being replaced.
func TestDetachStopsTheAttachGoroutinesBeforeRestoring(t *testing.T) {
	var log []string
	pf := &pipePtyFactory{t: t}
	session := newTmuxSession("detach", "claude", pf, recordingExec(&log, func() bool { return true }))
	require.NoError(t, session.Restore())
	attached := session.ptmx

	// Capture what Detach prints to stderr.
	errR, errW, err := os.Pipe()
	require.NoError(t, err)
	realStderr := os.Stderr
	os.Stderr = errW
	defer func() { os.Stderr = realStderr }()

	ch, err := session.Attach()
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		session.Detach()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Detach did not return: it is waiting for a goroutine that is not stopping")
	}
	select {
	case <-ch:
	default:
		t.Fatal("the attach channel must be closed by Detach")
	}

	os.Stderr = realStderr
	errW.Close()
	printed, _ := io.ReadAll(errR)
	require.NotContains(t, string(printed), "terminated without detaching")

	require.Equal(t, 2, pf.count, "one pty to attach, one restored after the detach")
	require.NotSame(t, attached, session.ptmx, "Detach leaves a new pty")
	_, err = attached.Stat()
	require.Error(t, err, "the attached pty is closed")
	_, err = session.ptmx.Stat()
	require.NoError(t, err, "the restored pty is open")

	// Attach sent a resize event, and its debounce timer fires 50 ms later, after
	// Detach has cleared t.ctx. It must not touch it (it once did, and panicked).
	time.Sleep(150 * time.Millisecond)
}
