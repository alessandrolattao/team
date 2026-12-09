// Package gh talks to GitHub through the gh executable, as the scripts did: same authentication, same calls.
//
// Every write that has a REST endpoint (a comment, an issue, a label, an assignee) goes through Rest, not
// through `gh issue comment`, `gh issue create` or `gh issue edit`: those go through GitHub's GraphQL API, which
// fails on a long body that the REST API takes. GraphQL stays only where REST has no endpoint (an issue's
// status, a project's fields).
package gh

import (
	"context"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/proc"
)

// Run runs gh with those arguments in dir.
func Run(dir string, args ...string) proc.Result {
	return proc.Run(dir, "gh", args...)
}

// RunIn runs gh with those arguments in dir, with the given input.
func RunIn(dir string, stdin io.Reader, args ...string) proc.Result {
	return proc.Cmd{Dir: dir, Stdin: stdin}.Run("gh", args...)
}

var transient = regexp.MustCompile(`(?m)HTTP 5[0-9]{2}|^error connecting to |^[A-Z][a-z]+ "https?://`)

// Transient tells whether gh's error says GitHub answered with a 5xx status ("gh: <message> (HTTP 502)") or
// could not be reached: a failed name lookup ("error connecting to api.github.com") or a connection that failed
// or broke ('Post "https://api.github.com/...": dial tcp ...: connection refused').
func Transient(stderr string) bool { return transient.MatchString(stderr) }

// waits are the pauses between the tries of a REST call, in seconds: 5 and 15, or REST_WAITS (for the tests).
func waits() []time.Duration {
	spec := os.Getenv("REST_WAITS")
	if spec == "" {
		spec = "5 15"
	}
	var out []time.Duration
	for f := range strings.FieldsSeq(spec) {
		s, err := strconv.ParseFloat(f, 64)
		if err != nil {
			s = 0
		}
		out = append(out, clock.Seconds(s))
	}
	return out
}

// Rest is `gh api` with those arguments, tried up to 3 times, 5 and 15 seconds apart (REST_WAITS, for the
// tests), while GitHub answers with a 5xx status or cannot be reached. Its result is the last try's: on a
// failure, its error and exit status, and no output. A body goes in a file (RestBody), never on stdin, which a
// second try could not read again.
func Rest(dir string, args ...string) proc.Result {
	left := waits()
	full := append([]string{"api"}, args...)
	for {
		r := Run(dir, full...)
		if r.Code == 0 || len(left) == 0 || !Transient(r.Stderr) {
			if r.Code != 0 {
				r.Stdout = ""
			}
			return r
		}
		_ = clock.Sleep(context.Background(), left[0]) // nothing ends it early: a signal ends the command, as it did the script
		left = left[1:]
	}
}

// RestBody is Rest with the body sent from a file (-F body=@<file>) holding body.
func RestBody(dir, body string, args ...string) proc.Result {
	f, err := os.CreateTemp("", "tmp.")
	if err != nil {
		return proc.Result{Code: 1, Stderr: err.Error() + "\n"}
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }() // a temporary file: nothing to do when it is already gone
	if _, err := f.WriteString(body); err != nil {
		_ = f.Close() // the write's error is the one to tell
		return proc.Result{Code: 1, Stderr: err.Error() + "\n"}
	}
	if err := f.Close(); err != nil {
		return proc.Result{Code: 1, Stderr: err.Error() + "\n"}
	}
	return Rest(dir, append(args, "-F", "body=@"+name)...)
}
