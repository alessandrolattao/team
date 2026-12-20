package cli

import (
	"cmp"
	"encoding/json"
	stdio "io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// message is one comment on an issue or a pull request of a repository, as team messages shows it and
// messages.jsonl keeps it, one JSON object a line: what the daemon's reading lists of it (commentRows).
type message struct {
	ID     string `json:"id"`
	At     int64  `json:"at"`    // when it was written, epoch seconds
	Repo   string `json:"repo"`  // <owner>/<name>
	Issue  string `json:"issue"` // the issue or pull request it is on
	Author string `json:"author"`
	Link   string `json:"link"`
	Signed string `json:"signed,omitempty"` // team note's hidden signature line, `<!-- team · <from> -->`; "" when none
	First  string `json:"first"`            // its first two non-empty lines
	Second string `json:"second,omitempty"`
}

// messageOf is the message of a row of commentRows, of that repository.
func messageOf(full string, row []string) message {
	at, _ := strconv.ParseInt(row[1], 10, 64)
	signed := row[5]
	if signed == "-" {
		signed = ""
	}
	return message{ID: row[0], At: at, Repo: full, Issue: row[3], Author: row[2], Link: row[4], Signed: signed, First: row[6], Second: row[7]}
}

// messagesFile is <team state>/messages.jsonl: each comment the daemon reads, once, as it reads it (team dispatch,
// its cycle or a nudge's reading), cut to its last 10000 lines when the daemon starts.
func messagesFile() string { return filepath.Join(state.TeamState(), "messages.jsonl") }

// keepMessage appends the message to messages.jsonl, one line in one write, its text as it is (no HTML escaping).
func keepMessage(m message) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(m) != nil {
		return
	}
	_ = fsx.Append(messagesFile(), b.String()) // team messages -f misses it, the history from GitHub has it
}

// isTake tells whether a comment's first line is a machine taking or releasing its issue (team claim):
// `**dispatcher · <machine>** takes #<n>`, `**<who>** releases #<n>`.
func isTake(first string) bool {
	if rest, ok := strings.CutPrefix(first, "**dispatcher · "); ok && strings.Contains(rest, "** takes #") {
		return true
	}
	return strings.HasPrefix(first, "**") && strings.Contains(first[2:], "** releases #")
}

// who is whom the message is from and to, and its text, as team messages shows them: `<from> → <to>` from the
// team's header (` · fyi` kept) and the message's own first line; a take or a release as its first line, the
// bold markers out, with no sender (who ""); a note `<from> (note)`; any other its author's login.
func (m message) who() (who, text string) {
	if h := commentHeader.FindStringSubmatch(m.First); h != nil {
		return h[1] + " → " + h[2] + h[3], m.Second
	}
	if isTake(m.First) {
		name, said, _ := strings.Cut(m.First[2:], "**")
		return "", name + said
	}
	if m.Signed != "" {
		return m.Signed + " (note)", m.First
	}
	return m.Author, m.First
}

// shownAt is a time as team messages shows it: local, to the second.
func shownAt(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05") }

// line is the message as team messages prints it: `<time> · <owner/name>#<n> · <from> → <to> · <first line> ·
// <link>`.
func (m message) line() string {
	who, text := m.who()
	parts := []string{shownAt(time.Unix(m.At, 0)), m.Repo + "#" + m.Issue}
	if who != "" {
		parts = append(parts, who)
	}
	return strings.Join(append(parts, text, m.Link), " · ")
}

// nudgeLine is a line of the daemon's log about a nudge: when, and what, from "nudge for " on.
var nudgeLine = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}) nudge for (.*)$`)

// nudgeRepo is the repository a nudge names, `<owner>/<name>#<n>` in its line.
var nudgeRepo = regexp.MustCompile(`([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)#[0-9]+`)

// shown is one line team messages prints, with its time and, for a message, its comment's id, to put the
// messages and the nudges in order.
type shown struct {
	at   time.Time
	id   int64 // a message's comment id, which GitHub gives in the order the comments were written; 0 a nudge
	line string
}

// shownOf is the message as team messages prints it, with its time and its id.
func shownOf(m message) shown {
	id, _ := strconv.ParseInt(m.ID, 10, 64)
	return shown{at: time.Unix(m.At, 0), id: id, line: m.line()}
}

// inOrder puts the lines in their order: by time; within a second the messages by their id, then the nudges,
// which follow the comment they are for, as they were logged.
func inOrder(all []shown) {
	slices.SortStableFunc(all, func(a, b shown) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		switch {
		case a.id == 0 && b.id == 0:
			return 0
		case a.id == 0:
			return 1
		case b.id == 0:
			return -1
		}
		return cmp.Compare(a.id, b.id)
	})
}

// nudgeOfLog is a line of the daemon's log as team messages shows it, a nudge this machine's daemon sent or got:
// `<time> · nudge · <what the log says of it>`; false for any other line, and for a nudge of another repository
// than the one asked ("" any).
func nudgeOfLog(l, only string) (shown, bool) {
	m := nudgeLine.FindStringSubmatch(l)
	if m == nil {
		return shown{}, false
	}
	at, err := time.ParseInLocation("2006-01-02 15:04:05", m[1], time.Local)
	if err != nil {
		return shown{}, false
	}
	if only != "" {
		r := nudgeRepo.FindStringSubmatch(m[2])
		if r == nil || !strings.EqualFold(r[1], only) {
			return shown{}, false
		}
	}
	return shown{at: at, line: shownAt(at) + " · nudge · " + m[2]}, true
}

// sinceOf is the time --since names, from now: a duration (Go's, `90m`, `2h`, `1h30m`, or days, `3d`), or a
// date, local unless it says its zone (`2026-12-09`, `2026-12-09 14:00`, `2026-12-09T14:00:05`, RFC 3339); false
// when it is none of them.
func sinceOf(s string, now time.Time) (time.Time, bool) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n >= 0 && days != "" && days[0] != '+' {
			return now.Add(-time.Duration(n) * 24 * time.Hour), true
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 && s[0] != '+' {
		return now.Add(-d), true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	for _, layout := range []string{"2006-01-02", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// thisMachinesRepos are the repositories the daemon runs a cycle for on this machine: those with a session here
// not done, in a checkout (localRepos), sorted.
func thisMachinesRepos() []string {
	var out []string
	for full := range localRepos(map[string]string{}, nil) {
		out = append(out, full)
	}
	slices.Sort(out)
	return out
}

// messagesUsage is team messages' usage line.
const messagesUsage = "usage: team messages [-f] [--repo <owner/name>] [--since <2h|3d|date>] [--nudges]"

// messages is the history of the team's messages, one line each, oldest first: every comment on the issues and
// pull requests of the repositories of this machine (those the daemon runs a cycle for here), or of one, from
// GitHub. Who writes to whom comes from the team's header; a note is `<from> (note)`, a take or a release as it
// is, any other comment its author's login.
//
//	team messages [--repo <owner/name>] [--since <when>] [--nudges]
//	team messages -f [--repo <owner/name>] [--nudges]
//
// --since: from when, 24 hours ago by default: a duration (`2h`, `90m`, `3d`) or a date (`2026-12-09`,
// `2026-12-09 14:00`, RFC 3339).
// -f: live instead, each new message as soon as the daemon reads it (messages.jsonl), with no GitHub call of its
// own; it ends at once when the daemon does not run here.
// --nudges: the nudges this machine's daemon sends and receives too, from its log, in their place by time.
func messages(io run.IO, args []string) error {
	const prog = "team messages"
	follow, nudges, only, since := false, false, "", ""
	for rest := args; len(rest) > 0; {
		switch rest[0] {
		case "-f":
			follow = true
			rest = rest[1:]
		case "--nudges":
			nudges = true
			rest = rest[1:]
		case "--repo":
			v, err := need(io, prog, rest, 1, "owner/name of the repository")
			if err != nil {
				return err
			}
			if !repo.IsRepoName(v) {
				io.Errln("'" + v + "' is not a repository: owner/name")
				return io.Fail(2, messagesUsage)
			}
			only = v
			rest = rest[2:]
		case "--since":
			v, err := need(io, prog, rest, 1, "from when: a duration (2h, 3d) or a date")
			if err != nil {
				return err
			}
			since = v
			rest = rest[2:]
		default:
			io.Errln("unknown argument '" + rest[0] + "'")
			return io.Fail(2, messagesUsage)
		}
	}
	if follow {
		if since != "" {
			io.Errln("-f prints what the daemon reads from now on: no --since with it")
			return io.Fail(2, messagesUsage)
		}
		return followMessages(io, only, nudges)
	}
	from := clock.Now().Add(-24 * time.Hour)
	if since != "" {
		t, ok := sinceOf(since, clock.Now())
		if !ok {
			io.Errln("--since '" + since + "': neither a duration (2h, 90m, 3d) nor a date (2026-12-09, 2026-12-09 14:00)")
			return io.Fail(2, messagesUsage)
		}
		from = t
	}
	repos := []string{only}
	if only == "" {
		if repos = thisMachinesRepos(); len(repos) == 0 {
			io.Println("no repository has a session on this machine")
			if !nudges {
				return nil
			}
		}
	}
	var all []shown
	failed := false
	iso := from.UTC().Format("2006-01-02T15:04:05Z")
	for _, full := range repos {
		res := listSince(io.Cwd, full, "since", "issues/comments?", commentRows, iso)
		if !res.OK() {
			why := strings.TrimSpace(res.Stderr)
			if why == "" {
				why = "gh exited " + strconv.Itoa(res.Code)
			}
			io.Errln("the comments of " + full + " cannot be read: " + oneLine(why))
			failed = true
			continue
		}
		for _, f := range rows(res.Stdout, 8) {
			if f[0] == "" {
				continue
			}
			all = append(all, shownOf(messageOf(full, f)))
		}
	}
	if nudges {
		for _, l := range fsx.Lines(clusterFile("daemon.log")) {
			if n, ok := nudgeOfLog(l, only); ok && !n.at.Before(from) {
				all = append(all, n)
			}
		}
	}
	inOrder(all)
	for _, s := range all {
		io.Println(s.line)
	}
	if failed {
		return run.Exit(1)
	}
	return nil
}

// followMessages is team messages -f: each message the daemon appends to messages.jsonl from now on, of that
// repository ("" any), and with nudges each nudge it logs, as they come, until a signal ends it.
func followMessages(io run.IO, only string, nudges bool) error {
	if !daemonRunning() {
		return io.Fail(1, "the daemon does not run on this machine, so nothing is read: team daemon status says how it stands, team daemon start starts it")
	}
	ctx, stop := signal.NotifyContext(io.Context(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	msgs := openTail(messagesFile())
	defer msgs.close()
	var log *tail
	if nudges {
		log = openTail(clusterFile("daemon.log"))
		defer log.close()
	}
	for {
		var batch []shown
		for _, l := range msgs.read() {
			var m message
			if json.Unmarshal([]byte(l), &m) != nil || m.ID == "" || (only != "" && !strings.EqualFold(m.Repo, only)) {
				continue
			}
			batch = append(batch, shownOf(m))
		}
		if log != nil {
			for _, l := range log.read() {
				if n, ok := nudgeOfLog(l, only); ok {
					batch = append(batch, n)
				}
			}
		}
		inOrder(batch)
		for _, s := range batch {
			io.Println(s.line)
		}
		if clock.Sleep(ctx, time.Second) != nil {
			return nil
		}
	}
}

// tail follows a file others append to, as tail -F: from its end when it is opened, then each whole line added.
// A file put in its place (the daemon cuts its files when it starts, writing a new one) is read from after the
// last line read, found in it, or whole when it is not there.
type tail struct {
	path string
	file *os.File
	rest string // the start of a line not ended yet
	last string // the last whole line read
}

// openTail opens the file at its end; a file not there yet is read whole once it is.
func openTail(path string) *tail {
	t := &tail{path: path}
	if f, err := os.Open(path); err == nil {
		t.file = f
		lines := t.lines(f)
		if len(lines) > 0 {
			t.last = lines[len(lines)-1]
		}
	}
	return t
}

// close closes the file followed.
func (t *tail) close() {
	if t.file != nil {
		_ = t.file.Close() // only read
	}
}

// lines are the whole lines from where the file was read up to its end, the start of one not ended kept for the
// next read.
func (t *tail) lines(f *os.File) []string {
	b, err := stdio.ReadAll(f)
	if err != nil && len(b) == 0 {
		return nil
	}
	text := t.rest + string(b)
	end := strings.LastIndexByte(text, '\n')
	if end < 0 {
		t.rest = text
		return nil
	}
	t.rest = text[end+1:]
	return strings.Split(text[:end], "\n")
}

// read is the lines added since the last read.
func (t *tail) read() []string {
	now, err := os.Stat(t.path)
	if err != nil {
		return nil // not there yet, or not now: the next read sees it
	}
	if t.file != nil {
		if was, err := t.file.Stat(); err == nil && os.SameFile(was, now) {
			if pos, err := t.file.Seek(0, stdio.SeekCurrent); err == nil && now.Size() >= pos {
				return t.keep(t.lines(t.file))
			}
		}
	}
	// Another file in its place, or the same one emptied: read from after the last line read, when it has it.
	f, err := os.Open(t.path)
	if err != nil {
		return nil
	}
	t.close()
	t.file, t.rest = f, ""
	lines := t.lines(f)
	for i := len(lines) - 1; i >= 0 && t.last != ""; i-- {
		if lines[i] == t.last {
			lines = lines[i+1:]
			break
		}
	}
	return t.keep(lines)
}

// keep records the last of the lines read and gives them back.
func (t *tail) keep(lines []string) []string {
	if len(lines) > 0 {
		t.last = lines[len(lines)-1]
	}
	return lines
}
