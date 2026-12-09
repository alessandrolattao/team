// Package run is what every command of the CLI runs with: the folder it runs in, its input and outputs, and
// the exit status it ends with.
package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// IO is a command's folder, input and outputs. A command run by another one gets the caller's folder and its
// own buffers, as a script run by another script with its output captured.
type IO struct {
	Cwd string
	In  io.Reader
	Out io.Writer
	Err io.Writer
	Ctx context.Context // what ends its waits early; none (context.Background) when nil
}

// Context is what ends the command's waits early: context.Background when it has none.
func (o IO) Context() context.Context {
	if o.Ctx == nil {
		return context.Background()
	}
	return o.Ctx
}

// Std is this process's own: its current folder (as $PWD gives it when it names it), stdin, stdout and stderr.
func Std() IO {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = os.Getenv("PWD")
	}
	return IO{Cwd: cwd, In: os.Stdin, Out: os.Stdout, Err: os.Stderr}
}

// Println writes the line and a newline to the output.
func (o IO) Println(line string) { _, _ = fmt.Fprintln(o.Out, line) } // as echo, which nobody checks

// Printf writes to the output.
func (o IO) Printf(format string, a ...any) { _, _ = fmt.Fprintf(o.Out, format, a...) } // as printf, unchecked

// Errln writes the line and a newline to the error output.
func (o IO) Errln(line string) { _, _ = fmt.Fprintln(o.Err, line) } // as echo >&2, unchecked

// Errf writes to the error output.
func (o IO) Errf(format string, a ...any) { _, _ = fmt.Fprintf(o.Err, format, a...) } // as printf >&2, unchecked

// ErrRaw writes text as it is to the error output, as `cat "$err" >&2`.
func (o IO) ErrRaw(text string) { _, _ = io.WriteString(o.Err, text) } // as cat >&2, unchecked

// OutRaw writes text as it is to the output.
func (o IO) OutRaw(text string) { _, _ = io.WriteString(o.Out, text) } // as cat, unchecked

// ReadAll is the whole input with its trailing newlines removed, as $(cat) gives it.
func (o IO) ReadAll() string {
	if o.In == nil {
		return ""
	}
	b, err := io.ReadAll(o.In)
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(b), "\n")
}

// Exit is the status a command ends with, once it has said why. A command returns it as its error.
type Exit int

func (e Exit) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// Code is the exit status an error stands for: 0 for none, its own for an Exit, 1 for any other.
func Code(err error) int {
	if err == nil {
		return 0
	}
	if e, ok := errors.AsType[Exit](err); ok {
		return int(e)
	}
	return 1
}

// Fail says why on the error output and ends with that status.
func (o IO) Fail(code int, line string) error {
	o.Errln(line)
	return Exit(code)
}

// Status ends with that status: nil for 0.
func Status(code int) error {
	if code == 0 {
		return nil
	}
	return Exit(code)
}

// Short is the first 7 characters of a commit, as ${1%"${1#???????}"} gives them.
func Short(sha string) string {
	if len(sha) <= 7 {
		return sha
	}
	return sha[:7]
}
