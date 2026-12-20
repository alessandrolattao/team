package cli

import (
	"bytes"
	"encoding/json"
	stdio "io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
)

// machineHost is this machine's name in the takes and in the cluster: its host name, which several installs may
// share ("fedora"), and the start of its machine id, which they do not. TEAM_MACHINE names it instead, for the
// tests (several daemons on one host).
func machineHost() string {
	if name := os.Getenv("TEAM_MACHINE"); name != "" {
		return name
	}
	h, err := os.Hostname()
	if err != nil {
		h = ""
	}
	h, _, _ = strings.Cut(h, ".")
	h = strings.Map(func(c rune) rune {
		switch {
		case c >= 'A' && c <= 'Z':
			return c + 32
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-':
			return c
		}
		return '-'
	}, h)
	if id, err := os.ReadFile("/etc/machine-id"); err == nil {
		first, _, _ := strings.Cut(string(id), "\n")
		if len(first) > 4 {
			first = first[:4]
		}
		if first != "" {
			h += "-" + first
		}
	}
	return h
}

// jsonStream reads the JSON values one after the other in text, as jq -s reads them.
func jsonStream(text string) []any {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.UseNumber()
	var out []any
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return out
		}
		v, err := ojson.ParseValue(raw)
		if err != nil {
			return out
		}
		out = append(out, v)
	}
}

// pages are the objects of the arrays gh api --paginate printed, one array per page, as jq -s 'add // []'
// joins them.
func pages(text string) []*ojson.Object {
	var out []*ojson.Object
	for _, v := range jsonStream(text) {
		list, _ := v.([]any)
		for _, e := range list {
			if o, ok := e.(*ojson.Object); ok {
				out = append(out, o)
			}
		}
	}
	return out
}

// firstLine is a comment's first line, its carriage returns removed.
func firstLine(body string) string {
	first, _, _ := strings.Cut(strings.ReplaceAll(body, "\r", ""), "\n")
	return first
}

// numberOf is a JSON number as a float, to order ids.
func numberOf(v any) float64 {
	if n, ok := v.(json.Number); ok {
		f, err := n.Float64()
		if err == nil {
			return f
		}
	}
	return 0
}

// take is one machine's take of an issue still standing: its comment's id and the machine.
type take struct {
	id   string
	host string
}

// takes are the takes of the issue still standing (standingTakes), none when GitHub cannot be read.
func takes(io run.IO, r *repo.Repo, issue string) []take {
	standing, _ := standingTakes(io, r, issue)
	return standing
}

// standingTakes are the takes of the issue still standing, oldest first, and whether GitHub could be read. Only the
// team's own account counts, as for the comments the daemon hands out.
func standingTakes(io run.IO, r *repo.Repo, issue string) ([]take, bool) {
	user := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
	login := user.Out()
	list := gh.Run(io.Cwd, "api", "--paginate", "repos/"+r.Full+"/issues/"+issue+"/comments?per_page=100")
	type comment struct {
		id    any
		first string
	}
	var all []comment
	for _, c := range pages(list.Stdout) {
		if ojson.Text(path(c, "user", "login")) != login {
			continue
		}
		all = append(all, comment{c.Get("id"), firstLine(c.String("body"))})
	}
	slices.SortStableFunc(all, func(a, b comment) int {
		x, y := numberOf(a.id), numberOf(b.id)
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return 0
	})
	q := regexp.QuoteMeta(issue)
	released := regexp.MustCompile(`^\*\*.*\*\* releases #` + q + `$`)
	taken := regexp.MustCompile(`^\*\*dispatcher · ([a-z0-9-]+)\*\* takes #` + q + `$`)
	since := 0.0
	for _, c := range all {
		if released.MatchString(c.first) && numberOf(c.id) > since {
			since = numberOf(c.id)
		}
	}
	var out []take
	for _, c := range all {
		if numberOf(c.id) <= since {
			continue
		}
		if m := taken.FindStringSubmatch(c.first); m != nil {
			out = append(out, take{ojson.Text(c.id), m[1]})
		}
	}
	return out, user.OK() && list.OK()
}

// envSeconds is a wait of the command: def seconds, or the seconds in the environment variable name, which the
// tests set to shorten it (CLAIM_WAIT, MERGE_CHECKS_LOOK, MAIN_CI_LOOK, SPIKE_LOOK).
func envSeconds(name string, def float64) time.Duration {
	s, err := strconv.ParseFloat(os.Getenv(name), 64)
	if os.Getenv(name) == "" || err != nil {
		s = def
	}
	return clock.Seconds(s)
}

// claim is which machine works on an issue, decided on GitHub, so two machines never start a developer on the
// same one. A machine takes an issue with a comment; 30 seconds later the oldest take still standing wins (a
// release ends every take before it). The winner sets the issue In progress; a loser deletes its own take.
// Every machine reads the same comments, so they all agree on the winner.
//
//	team claim take <issue>               exit 0 when this machine has it, 1 when another one does or its take is not confirmed (said)
//	team claim release <issue> "<why>"    ends the takes: the issue is Todo and free again (a takeover)
//	team claim who <issue>                the machine that has it, or nothing
//
// The first lines of these comments are a contract between machines and versions: only ever extended.
//
//	**dispatcher · <host>** takes #<n>
//	**<who>** releases #<n>
func claim(io run.IO, args []string) error {
	const prog = "team claim"
	action, err := need(io, prog, args, 0, "take, release or who")
	if err != nil {
		return err
	}
	issue := arg(args, 1)
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	host := machineHost()
	switch action {
	case "who":
		if t := takes(io, r, issue); len(t) > 0 {
			io.Println(t[0].host)
		}
	case "take":
		if issue == "" {
			return io.Fail(2, "usage: team claim take <issue>")
		}
		if t := takes(io, r, issue); len(t) > 0 {
			if t[0].host == host {
				io.Println("issue " + issue + ": already taken by this machine (" + host + ")")
				return nil
			}
			io.Println("issue " + issue + ": taken by " + t[0].host)
			return run.Exit(1)
		}
		res := gh.RestBody(io.Cwd, "**dispatcher · "+host+"** takes #"+issue+"\n\nA developer starts on "+host+", unless another machine took the issue first.\n",
			"repos/"+r.Full+"/issues/"+issue+"/comments", "--jq", ".html_url")
		io.ErrRaw(res.Stderr)
		if !res.OK() {
			return run.Exit(res.Code)
		}
		link := res.Out()
		mine := link[strings.LastIndex(link, "-")+1:]
		_ = clock.Sleep(io.Context(), envSeconds("CLAIM_WAIT", 30)) // as sleep: a signal ends the command
		winner := ""
		if t := takes(io, r, issue); len(t) > 0 {
			winner = t[0].host
		}
		if winner == host {
			_ = issueStatus(run.IO{Cwd: io.Cwd, In: strings.NewReader(""), Out: stdio.Discard, Err: stdio.Discard}, []string{issue, "in_progress"}) // taken all the same: the status follows at the next change
			io.Println("issue " + issue + ": taken by this machine (" + host + ")")
			return nil
		}
		_ = gh.Rest(io.Cwd, "-X", "DELETE", "repos/"+r.Full+"/issues/comments/"+mine) // a take left behind loses to the older one all the same
		if winner == "" {
			io.Println("issue " + issue + ": take not confirmed, released") // its own take not read back: no machine has it
			return run.Exit(1)
		}
		io.Println("issue " + issue + ": taken by " + winner)
		return run.Exit(1)
	case "release":
		why, err := need(io, prog, args, 2, "why the issue is released")
		if err != nil {
			return err
		}
		who := repo.AddressOf(session())
		if who == "team" {
			who = "dispatcher · " + host
		}
		res := gh.RestBody(io.Cwd, "**"+who+"** releases #"+issue+"\n\n"+why+"\n", "repos/"+r.Full+"/issues/"+issue+"/comments")
		io.ErrRaw(res.Stderr)
		if !res.OK() {
			return run.Exit(res.Code)
		}
		_ = issueStatus(run.IO{Cwd: io.Cwd, In: strings.NewReader(""), Out: stdio.Discard, Err: stdio.Discard}, []string{issue, "todo"}) // released all the same: the status follows at the next change
		io.Println("issue " + issue + ": released, Todo again")
	default:
		return io.Fail(2, "usage: team claim take|release|who <issue>")
	}
	return nil
}
