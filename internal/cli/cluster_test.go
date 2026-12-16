package cli

import (
	"bytes"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/run"
)

// The wait of a command for the daemon that restarts on this machine, on a fake clock: whether it waits, how often
// it tries the socket again, when it gives up, and what it says.

// errNoSocket is the error of a dial to a socket that is not there.
var errNoSocket = errors.New("dial unix daemon.sock: connect: no such file or directory")

// dialAfter is a dial that fails n times, then connects; tries counts its calls.
func dialAfter(n int, tries *int) func() (net.Conn, error) {
	return func() (net.Conn, error) {
		*tries++
		if *tries <= n {
			return nil, errNoSocket
		}
		c, other := net.Pipe()
		_ = other.Close() // nothing is asked on it
		return c, nil
	}
}

// restartOnFake runs the test on a fake clock at start, RESTART_WAIT unset.
func restartOnFake(t *testing.T) *clock.Fake {
	t.Helper()
	t.Setenv("RESTART_WAIT", "")
	f := clock.NewFake(start)
	t.Cleanup(clock.Use(f))
	return f
}

const restartLine = "the daemon is restarting on this machine: waiting for it (up to 60 seconds)\n"

// A socket that answers: connected at once, nothing said, no wait.
func TestWaitDaemonAnswers(t *testing.T) {
	f := restartOnFake(t)
	var errOut bytes.Buffer
	tries := 0
	c, err := waitDaemon(run.IO{Err: &errOut}, dialAfter(0, &tries), func() bool { return true })
	if err != nil || c == nil {
		t.Fatalf("not connected: %v", err)
	}
	_ = c.Close()
	if errOut.String() != "" || tries != 1 || len(f.Slept()) != 0 {
		t.Errorf("said %q, %d tries, slept %v", errOut.String(), tries, f.Slept())
	}
}

// A socket that does not answer with no daemon restarting: the error at once, as before, nothing said.
func TestWaitDaemonNotRestarting(t *testing.T) {
	f := restartOnFake(t)
	var errOut bytes.Buffer
	tries := 0
	_, err := waitDaemon(run.IO{Err: &errOut}, dialAfter(5, &tries), func() bool { return false })
	if !errors.Is(err, errNoSocket) || errOut.String() != "" || tries != 1 || len(f.Slept()) != 0 {
		t.Errorf("error %v, said %q, %d tries, slept %v", err, errOut.String(), tries, f.Slept())
	}
}

// A daemon that restarts: said once, the socket tried again every second until it answers.
func TestWaitDaemonRestarts(t *testing.T) {
	f := restartOnFake(t)
	var errOut bytes.Buffer
	tries := 0
	c, err := waitDaemon(run.IO{Err: &errOut}, dialAfter(4, &tries), func() bool { return true })
	if err != nil || c == nil {
		t.Fatalf("not connected: %v", err)
	}
	_ = c.Close()
	if errOut.String() != restartLine {
		t.Errorf("said %q", errOut.String())
	}
	if tries != 5 || !slices.Equal(f.Slept(), pauses(4, time.Second)) {
		t.Errorf("%d tries, slept %v", tries, f.Slept())
	}
}

// A daemon that does not come back within 60 seconds: the last error, as before, said once.
func TestWaitDaemonGivesUp(t *testing.T) {
	f := restartOnFake(t)
	var errOut bytes.Buffer
	tries := 0
	_, err := waitDaemon(run.IO{Err: &errOut}, dialAfter(1000, &tries), func() bool { return true })
	if !errors.Is(err, errNoSocket) || errOut.String() != restartLine {
		t.Errorf("error %v, said %q", err, errOut.String())
	}
	if elapsed(f) != 60 || tries != 61 {
		t.Errorf("gave up after %ds, %d tries", elapsed(f), tries)
	}
}

// RESTART_WAIT sets the wait, and the line says it.
func TestWaitDaemonKnob(t *testing.T) {
	f := restartOnFake(t)
	t.Setenv("RESTART_WAIT", "2")
	var errOut bytes.Buffer
	tries := 0
	_, err := waitDaemon(run.IO{Err: &errOut}, dialAfter(1000, &tries), func() bool { return true })
	if err == nil || !strings.Contains(errOut.String(), "(up to 2 seconds)") || elapsed(f) != 2 {
		t.Errorf("error %v, said %q, after %ds", err, errOut.String(), elapsed(f))
	}
}

// A command told to stop while it waits (a SIGINT): it stops waiting at once, with the error.
func TestWaitDaemonStopped(t *testing.T) {
	f := restartOnFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.OnSleep = func(_ time.Duration, n int) {
		if n == 3 {
			cancel()
		}
	}
	var errOut bytes.Buffer
	tries := 0
	_, err := waitDaemon(run.IO{Err: &errOut, Ctx: ctx}, dialAfter(1000, &tries), func() bool { return true })
	if !errors.Is(err, errNoSocket) || tries != 3 || elapsed(f) != 2 {
		t.Errorf("error %v, %d tries, after %ds", err, tries, elapsed(f))
	}
}
