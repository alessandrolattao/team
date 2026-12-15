// Package proc runs the executables the team works through (gh, git, claude) the way the scripts ran them: in a
// folder, with an environment, their output read back whole.
package proc

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Result is what a command left: its output, its error output and its exit status (127 when it could not
// start at all, as a shell says of a command it cannot find).
type Result struct {
	Stdout string
	Stderr string
	Code   int
}

// OK tells whether the command exited 0.
func (r Result) OK() bool { return r.Code == 0 }

// Out is the output with its trailing newlines removed, as $(...) gives it in a shell.
func (r Result) Out() string { return strings.TrimRight(r.Stdout, "\n") }

// Cmd is one command to run.
type Cmd struct {
	Dir    string    // the folder it runs in; the current one when empty
	Env    []string  // its whole environment; this process's when nil
	Stdin  io.Reader // nothing (an empty input) when nil
	Stdout io.Writer // when set, the output goes there instead of Result.Stdout
	Stderr io.Writer // when set, the error output goes there instead of Result.Stderr
}

// Run runs name with args.
func (c Cmd) Run(name string, args ...string) Result {
	cmd := exec.Command(name, args...)
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	if c.Stdin != nil {
		cmd.Stdin = c.Stdin
	}
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	}
	cmd.Stderr = &errOut
	if c.Stderr != nil {
		cmd.Stderr = c.Stderr
	}
	err := cmd.Run()
	r := Result{Stdout: out.String(), Stderr: errOut.String()}
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			r.Code = exit.ExitCode()
			if r.Code < 0 {
				r.Code = 1
			}
		} else {
			r.Code = 127
			if r.Stderr == "" && c.Stderr == nil {
				r.Stderr = err.Error() + "\n"
			}
		}
	}
	return r
}

// Run runs name with args in dir, with this process's environment and no input.
func Run(dir, name string, args ...string) Result {
	return Cmd{Dir: dir}.Run(name, args...)
}

// Claude runs claude with args, as Run does, its environment (this process's when Env is nil) less GH_REPO:
// Claude Code's background process keeps the environment of the claude that started it and hands it to every
// session it starts later, of any repository, whose gh calls would then go to the repository it names. A
// session gets its own repository through its settings instead.
func (c Cmd) Claude(args ...string) Result {
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	c.Env = Unset(env, "GH_REPO")
	return c.Run("claude", args...)
}

// Claude runs claude with args in dir, with this process's environment less GH_REPO (Cmd.Claude) and no input.
func Claude(dir string, args ...string) Result {
	return Cmd{Dir: dir}.Claude(args...)
}

var claudeVar = regexp.MustCompile(`^CLAUDE[A-Z_]*$`)

// IsClaudeVar tells whether the environment variable is one of Claude Code's: CLAUDE followed by capitals and
// underscores only.
func IsClaudeVar(name string) bool { return claudeVar.MatchString(name) }

// WithoutClaude is this process's environment less every CLAUDE* variable (as `env | grep -o '^CLAUDE[A-Z_]*'`
// finds them), except those named in keep: what a session's own identity would otherwise pass on to the
// sessions and processes it starts.
func WithoutClaude(keep ...string) []string {
	return Without(os.Environ(), keep...)
}

// Without is env less every CLAUDE* variable, except those named in keep.
func Without(env []string, keep ...string) []string {
	var out []string
outer:
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if claudeVar.MatchString(name) {
			for _, k := range keep {
				if k == name {
					out = append(out, kv)
					continue outer
				}
			}
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Set returns env with name set to value, in place of any value it had.
func Set(env []string, name, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if n, _, _ := strings.Cut(kv, "="); n == name {
			continue
		}
		out = append(out, kv)
	}
	return append(out, name+"="+value)
}

// Unset returns env without name.
func Unset(env []string, name string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if n, _, _ := strings.Cut(kv, "="); n == name {
			continue
		}
		out = append(out, kv)
	}
	return out
}
