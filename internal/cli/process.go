package cli

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// self is the path of this binary, as it was when the command started: a binary replaced on disk since (an
// update) keeps running from the old file, and its path names the new one.
func self() string {
	p, err := os.Executable()
	if err != nil {
		return "team"
	}
	return strings.TrimSuffix(p, " (deleted)")
}

// detach starts the binary at path with those arguments in dir, in a session of its own (setsid), its input
// none and its output appended to log, and leaves it running.
func detach(path, dir, log string, args ...string) error {
	out, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }() // the child has its own copy
	cmd := exec.Command(path, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// pidAlive tells whether a process with that pid exists, as kill -0.
func pidAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}
