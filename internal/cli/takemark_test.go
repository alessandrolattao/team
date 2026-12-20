package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// markedAt is when the starts of these tests marked their takes, and long is how long ago the daemon last looked
// at a mark due again.
var (
	markedAt = time.Now().Add(-11 * time.Minute)
	long     = 11 * time.Minute
)

// marked is the mark a start of issue 5 of test/repo left, its process gone, last looked at that long ago.
func marked(t *testing.T, ago time.Duration) string {
	t.Helper()
	r := &repo.Repo{Full: "test/repo", Short: "repo", Dir: state.RepoDir("test_repo"), Root: "/src/repo"}
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := markTake(r, "5")
	if err != nil || m == nil {
		t.Fatalf("markTake = %v, %v", m, err)
	}
	m.at = markedAt.Unix()
	if err := m.write(); err != nil {
		t.Fatal(err)
	}
	m.close()
	at := time.Now().Add(-ago)
	if err := os.Chtimes(m.path, at, at); err != nil {
		t.Fatal(err)
	}
	return m.path
}

// developer records a developer of issue 5 of test/repo in that state, started at that time (0 not recorded).
func developer(t *testing.T, id, is string, started int64) {
	t.Helper()
	if err := os.MkdirAll(state.Dir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	at := ""
	if started != 0 {
		at = `,"started":` + strconv.FormatInt(started, 10)
	}
	if err := os.WriteFile(state.File(id, "status"), []byte(`{"role":"dev","repo":"test/repo","issue":5,"state":"`+is+`"`+at+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A mark says what its start was: when, the repository, its main checkout and the account, as the daemon reads
// them back, and what the tech lead was told of it.
func TestTakeMarkReadBack(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "/home/u/.claude-acme")
	path := marked(t, long)
	m, ok := dueMark(path)
	if !ok {
		t.Fatal("the mark is not due")
	}
	if m.issue != "5" || m.at != markedAt.Unix() || m.repo != "test/repo" || m.root != "/src/repo" || m.config != "/home/u/.claude-acme" || m.told != "" {
		t.Errorf("read back %+v", m)
	}
	m.told = "a session"
	if err := m.write(); err != nil {
		t.Fatal(err)
	}
	m.close()
	if err := os.Chtimes(path, markedAt, markedAt); err != nil {
		t.Fatal(err)
	}
	again, ok := dueMark(path)
	if !ok || again.told != "a session" || again.root != "/src/repo" {
		t.Errorf("told: read back %+v, %v", again, ok)
	}
}

// Which marks the daemon reads GitHub for, by what this machine alone knows: one not looked at for 10 minutes,
// whose start has ended and whose developer has no record here. One whose developer is recorded, in any state,
// goes; one of a start still under way, however long ago it began (a machine suspended in between), stays.
func TestDueMark(t *testing.T) {
	for _, c := range []struct {
		name      string
		ago       time.Duration
		dev       string // the state of a developer recorded, "" none
		started   int64
		underWay  bool
		due, left bool
	}{
		{name: "a start that never finished", ago: long, due: true, left: true},
		{name: "less than 10 minutes ago", ago: 9 * time.Minute, left: true},
		{name: "its start still under way", ago: time.Hour, underWay: true, left: true},
		{name: "its developer at work", ago: long, dev: "working", started: markedAt.Unix() + 40},
		{name: "its developer stuck", ago: long, dev: "stuck", started: markedAt.Unix() + 40},
		{name: "its developer done", ago: long, dev: "done", started: markedAt.Unix() + 40},
		{name: "a developer recorded with no start time", ago: long, dev: "stuck"},
		{name: "a developer done before this start", ago: long, dev: "done", started: markedAt.Unix() - 3600, due: true, left: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			path := marked(t, c.ago)
			if c.dev != "" {
				developer(t, "a", c.dev, c.started)
			}
			if c.underWay {
				f, held, err := holdMark(path, os.O_RDWR)
				if err != nil || held {
					t.Fatalf("holdMark = %v, %v", held, err)
				}
				defer func() { _ = f.Close() }()
			}
			m, ok := dueMark(path)
			if ok {
				m.close()
			}
			if ok != c.due || fsx.IsFile(path) != c.left {
				t.Errorf("due %v, left %v; want %v, %v", ok, fsx.IsFile(path), c.due, c.left)
			}
		})
	}
}

// A mark cut short, by a machine that went down as it was written, was written before its take: it goes.
func TestDueMarkUnreadable(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := marked(t, long)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, markedAt, markedAt); err != nil {
		t.Fatal(err)
	}
	if _, ok := dueMark(path); ok || fsx.IsFile(path) {
		t.Errorf("due %v, left %v; want false, false", ok, fsx.IsFile(path))
	}
}

// A second start of the issue is refused while the first holds its mark, and marks its own take once it has ended;
// a mark removed while another start waited for it is made again, never written in the file removed.
func TestMarkTakeOneAtATime(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	r := &repo.Repo{Full: "test/repo", Dir: state.RepoDir("test_repo"), Root: "/src/repo"}
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := markTake(r, "5")
	if err != nil || m == nil {
		t.Fatalf("markTake = %v, %v", m, err)
	}
	if other, err := markTake(r, "5"); other != nil || err != nil {
		t.Fatalf("a second start while the first goes on: %v, %v", other, err)
	}
	m.remove()
	if fsx.IsFile(m.path) {
		t.Fatal("the mark is still there")
	}
	again, err := markTake(r, "5")
	if err != nil || again == nil || !fsx.NonEmpty(again.path) {
		t.Fatalf("a start after it: %v, %v", again, err)
	}
	again.close()
}

// stubs puts a fake gh and a fake claude first on PATH. gh answers with the issue's
// state and status and with its comments as given, "" a failure, and logs the body of each comment written, a line
// each, in log; claude lists the agents in the worktrees as given, "" a failure.
func stubs(t *testing.T, issue, comments, agents string) (log string) {
	t.Helper()
	bin := t.TempDir()
	log = filepath.Join(bin, "log")
	for name, text := range map[string]string{"issue": issue, "comments": comments, "agents": agents} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{
		"gh": `#!/bin/sh
cd "` + bin + `" || exit 1
case "$*" in
"api user --jq .login") echo tester ;;
"repo view test/repo --json nameWithOwner --jq .nameWithOwner") echo test/repo ;;
*"state status {"*) echo read >>reads; [ -s issue ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }; cat issue ;;
"api --paginate repos/test/repo/issues/5/comments?per_page=100") [ -s comments ] || { echo "HTTP 502: Bad Gateway" >&2; exit 1; }; cat comments ;;
"api repos/test/repo/issues/5/comments "*) for a in "$@"; do case "$a" in body=@*) tr '\n' '|' <"${a#body=@}" >>log; echo >>log ;; esac; done ;;
*) ;;
esac
`,
		"claude": `#!/bin/sh
cd "` + bin + `" || exit 1
[ -s agents ] || exit 1
case "$*" in *.worktrees) cat agents ;; *) echo '[]' ;; esac
`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REST_WAITS", "0")
	return log
}

// What the daemon does of a take whose start never finished, by what GitHub and the agent list say of its issue.
func TestGiveBackUnfinished(t *testing.T) {
	const (
		inProgress = "OPEN\tIn progress\tstarted\n"
		ours       = `[{"id":1,"user":{"login":"tester"},"body":"**dispatcher · box** takes #5"}]`
		theirs     = `[{"id":1,"user":{"login":"tester"},"body":"**dispatcher · box** takes #5"},{"id":2,"user":{"login":"tester"},"body":"**tech lead** releases #5"},{"id":3,"user":{"login":"tester"},"body":"**dispatcher · other** takes #5"}]`
		released   = `[{"id":1,"user":{"login":"tester"},"body":"**dispatcher · box** takes #5"},{"id":2,"user":{"login":"tester"},"body":"**tech lead** releases #5"}]`
		others     = `[{"id":"aaaa1111","sessionId":"x","name":"repo · dev #55 · in progress · T"},{"id":"aaaa2222","sessionId":"y","name":"repo · qa #5 · in progress · T"}]`
		its        = `[{"id":"bbbb1111","sessionId":"z","name":"repo · dev #5 · in progress · T"}]`
		release    = "**dispatcher · box** releases #5||its developer never started on box|\n"
		toTechLead = "**dispatcher · box → tech lead** · fyi||Its developer never started on box"
		unrecorded = "**dev #5 → tech lead**||Written by the plugin, not by the agent: "
	)
	for _, c := range []struct {
		name, issue, comments, agents string
		gives, tells, left            bool
		says                          string
	}{
		{name: "In progress, the take this machine's", issue: inProgress, comments: ours, agents: others, gives: true},
		{name: "Todo, its take never won", issue: "OPEN\tTodo\tunstarted\n", comments: ours, agents: others, gives: true},
		{name: "with no status", issue: "OPEN\t\t\n", comments: ours, agents: others, gives: true},
		{name: "In review", issue: "OPEN\tIn review\tstarted\n", comments: ours, agents: others},
		{name: "Done", issue: "OPEN\tDone\tcompleted\n", comments: ours, agents: others},
		{name: "closed", issue: "CLOSED\tIn progress\tstarted\n", comments: ours, agents: others},
		{name: "taken by another machine since", issue: inProgress, comments: theirs, agents: others},
		{name: "no take standing", issue: inProgress, comments: released, agents: others},
		{name: "its status cannot be read", comments: ours, agents: others, left: true},
		{name: "its takes cannot be read", issue: inProgress, agents: others, left: true},
		{name: "a session of it runs unrecorded", issue: inProgress, comments: ours, agents: its, tells: true, left: true, says: "bbbb1111"},
		{name: "the agent list cannot be read", issue: inProgress, comments: ours, tells: true, left: true, says: "cannot be read"},
		{name: "taken by another machine, a session of it here", issue: inProgress, comments: theirs, agents: its},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			t.Setenv("CLAUDE_CONFIG_DIR", "/home/u/.claude-acme")
			t.Setenv("CLAUDE_CODE_SESSION_ID", "")
			t.Setenv("TEAM_MACHINE", "box")
			t.Cleanup(func() { gh.SetRepo("") }) // set by the release
			log := stubs(t, c.issue, c.comments, c.agents)
			path := marked(t, long)
			checkout := t.TempDir()
			for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/test/repo.git"}} {
				if res := proc.Run(checkout, "git", args...); !res.OK() {
					t.Fatal(res.Stderr)
				}
			}
			look := func() string {
				var out bytes.Buffer
				io := run.IO{Cwd: checkout, In: strings.NewReader(""), Out: &out, Err: &out}
				r := &repo.Repo{IO: io, Full: "test/repo", Short: "repo", Key: "test_repo", Dir: state.RepoDir("test_repo"), Root: "/src/repo", Worktrees: "/src/repo.worktrees"}
				(&cycle{io: io, r: r}).unfinishedStarts()
				b, _ := os.ReadFile(log) // none written is none
				return string(b)
			}
			said := look()
			switch {
			case c.gives && (!strings.HasPrefix(said, release+toTechLead) || strings.Count(said, "\n") != 2):
				t.Errorf("wrote %q, want the release and a comment to the tech lead", said)
			case c.tells && (!strings.HasPrefix(said, unrecorded) || !strings.Contains(said, c.says) || strings.Count(said, "\n") != 1):
				t.Errorf("wrote %q, want one comment to the tech lead that says %q", said, c.says)
			case !c.gives && !c.tells && said != "":
				t.Errorf("wrote %q, want nothing", said)
			}
			if fsx.IsFile(path) != c.left {
				t.Errorf("the mark left: %v, want %v", !c.left, c.left)
			}
			if !c.left {
				return
			}
			// Looked at just now: not again before 10 minutes; then the tech lead is told no second time.
			reads := filepath.Join(filepath.Dir(log), "reads")
			before := len(fsx.Lines(reads))
			look()
			if n := len(fsx.Lines(reads)); n != before {
				t.Errorf("GitHub read again at once: %d reads, then %d", before, n)
			}
			if err := os.Chtimes(path, markedAt, markedAt); err != nil {
				t.Fatal(err)
			}
			if again := look(); again != said {
				t.Errorf("10 minutes later it wrote %q, want nothing more than %q", again, said)
			}
			if n := len(fsx.Lines(reads)); n != before+1 {
				t.Errorf("GitHub read %d times 10 minutes later, want once", n-before)
			}
		})
	}
}

// The marks of another account are left to the command run on it, whose agent list has their sessions.
func TestUnfinishedStartsOfAnotherAccount(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "/home/u/.claude-acme")
	log := stubs(t, "OPEN\tIn progress\tstarted\n", `[]`, `[]`)
	path := marked(t, long)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	r := &repo.Repo{Full: "test/repo", Short: "repo", Dir: state.RepoDir("test_repo")}
	(&cycle{io: run.IO{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}, r: r}).unfinishedStarts()
	if fsx.IsFile(filepath.Join(filepath.Dir(log), "reads")) || !fsx.IsFile(path) || !fsx.OlderThan(path, 10) {
		t.Error("a mark of another account was looked at")
	}
}
