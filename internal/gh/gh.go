// Package gh talks to GitHub through the gh executable, as the scripts did: same authentication, same calls.
//
// Every write that has a REST endpoint (a comment, an issue, a label, an assignee) goes through Rest, not
// through `gh issue comment`, `gh issue create` or `gh issue edit`: those go through GitHub's GraphQL API, which
// fails on a long body that the REST API takes. GraphQL stays only where REST has no endpoint (an issue's
// status, a project's fields), and a comment with files attached goes through `gh issue comment --attach` or
// `gh pr comment --attach` (Comment): the REST API uploads no file.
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

// repo is the repository the gh commands of this process work on (SetRepo), "" until the command resolves one.
var repo string

// SetRepo makes <owner>/<name> the repository of every gh command this process runs from now on: GH_REPO in
// that command's own environment (Env), never in this process's, so no other process this one starts inherits
// it. A command that names another repository (--repo, a path) still works on that one.
func SetRepo(full string) { repo = full }

// Env is the environment of a gh command: env (this process's when nil) with GH_REPO naming the repository
// SetRepo set; env as it is when none is set.
func Env(env []string) []string {
	if repo == "" {
		return env
	}
	if env == nil {
		env = os.Environ()
	}
	return proc.Set(env, "GH_REPO", repo)
}

// Run runs gh with those arguments in dir, in its environment (Env).
func Run(dir string, args ...string) proc.Result {
	return proc.Cmd{Dir: dir, Env: Env(nil)}.Run("gh", args...)
}

// RunIn runs gh with those arguments in dir, in its environment (Env), with the given input.
func RunIn(dir string, stdin io.Reader, args ...string) proc.Result {
	return proc.Cmd{Dir: dir, Env: Env(nil), Stdin: stdin}.Run("gh", args...)
}

var transient = regexp.MustCompile(`(?m)HTTP 5[0-9]{2}|Something went wrong while executing your query|^error connecting to |^[A-Z][a-z]+ "https?://`)

// Transient tells whether gh's error says GitHub answered with a 5xx status ("gh: <message> (HTTP 502)"), or
// with GraphQL's own failure ("GraphQL: Something went wrong while executing your query on <time>. Please
// include `<id>` when reporting this issue."), or could not be reached: a failed name lookup ("error connecting
// to api.github.com") or a connection that failed or broke ('Post "https://api.github.com/...": dial tcp ...:
// connection refused').
func Transient(stderr string) bool { return transient.MatchString(stderr) }

// waits are the pauses between the tries of a call, in seconds: def, or those in the environment variable name
// (for the tests).
func waits(name, def string) []time.Duration {
	spec := os.Getenv(name)
	if spec == "" {
		spec = def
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
// tests), while its error is transient (Transient). Its result is the last try's: on a failure, its error and
// exit status, and no output. A body goes in a file (RestBody), never on stdin, which a second try could not
// read again.
func Rest(dir string, args ...string) proc.Result {
	left := waits("REST_WAITS", "5 15")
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

// Again is gh with those arguments, tried again up to 3 times, 10 seconds apart (AGAIN_WAITS, for the tests),
// while its error is transient (Transient): the calls of a developer's start once its machine took the issue,
// which would otherwise give the take back for an error the next machine meets too. A call that creates
// something, which GitHub may have made all the same when its answer failed, is tried again only when undone,
// asked after each wait, says it did not land; nil for a call that only reads. Its result is the last try's.
func Again(dir string, undone func() bool, args ...string) proc.Result {
	left := waits("AGAIN_WAITS", "10 10 10")
	for {
		r := Run(dir, args...)
		if r.OK() || len(left) == 0 || !Transient(r.Stderr) {
			return r
		}
		_ = clock.Sleep(context.Background(), left[0]) // nothing ends it early: a signal ends the command, as for Rest
		left = left[1:]
		if undone != nil && !undone() {
			return r
		}
	}
}

// Comment posts body as a comment on the issue or pull request n of the repository full, with the files attached,
// each `<file>#<alt text>` or `<file>`, its path relative to dir: `gh issue comment --attach`, or `gh pr comment
// --attach` on a pull request, the body on its input. gh uploads each file and puts it where body references it
// (`![<alt text>](<file>)`), else at the end of the comment, after body. Tried once. Its output is the comment's
// link.
func Comment(dir, full, n, body string, files []string) proc.Result {
	kind := "issue"
	if Run(dir, "pr", "view", n, "-R", full, "--json", "number").OK() {
		kind = "pr"
	}
	args := []string{kind, "comment", n, "-R", full, "--body-file", "-"}
	for _, f := range files {
		args = append(args, "--attach", f)
	}
	return RunIn(dir, strings.NewReader(body), args...)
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
