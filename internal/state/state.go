// Package state is where the team keeps its state. One place serves every Claude Code account, since session
// ids are unique across them.
//
//	<team state>/sessions/<id>/   one folder per session: role, cwd, config, alive, idle, status, color, name,
//	                              asked, blocked, wake, commented, version (what the hooks module and the CLI
//	                              read and write), questions (what an agent asked on GitHub, one line each: when,
//	                              the thread, whom, the comment's link, its first line), permission (the tool a permission prompt asks for, team hook
//	                              session-blocked), stuck.told (the since of the stuck spell the dispatcher told
//	                              the tech lead), placeholders (each placeholder of the brief a developer,
//	                              reviewer, QA agent or spike was launched with and its value, a JSON object:
//	                              team hook compacted names them)
//	<team state>/repos/<key>/     one folder per repository: the checkout lock, the dispatcher's lock and
//	                              cursor, QA and review records, the board, `seen` (what reached its tech
//	                              leads: hooks/sessions.tsx, team mentions), and `base` and `remote` (the
//	                              default branch and the git remote of the repository)
//	<team state>/messages.jsonl   each comment the daemon reads, as it reads it (team messages -f)
//	<team data>/                  what is kept: the tech leads' notes, spike reports, other repositories' messages
//
// The status of a session is one JSON object, written by the CLI and the hooks module, never by the model:
//
//	{"role", "repo", "name", "issue", "title", "topic", "place", "state", "detail", "since", "stage", "branch",
//	 "busy_until", "tested_head", "head", "asked_on", "waits_on", "resume_to", "started"}
//
// stage: the step a developer, a reviewer or a QA agent is at, one of Stages, which the board shows beside its
// state: the commands that mark a step write it (SetStage), and the developer writes testing (team stage).
// head: the pushed head a reviewer reads, from its request (team start-review): team review pass records it.
// asked_on: the issue where the session asked the user on GitHub (team comment); absent when it asked in its
// own chat (team hook asks), where the user answers it directly.
// waits_on: whom the session waits on since it wrote to them on GitHub (team comment, or team dispatch posting
// a question it left in its chat): the address ("tech lead", "dev #42", "review #42", "qa #42"), or "the user"
// for a tech lead's question to the user. A comment from them ends the wait (hooks/sessions.tsx); a Set
// removes it, except on a done session, which it leaves as it is; a new wait records its own.
// resume_to: the wait a turn's end puts back (hooks/sessions.tsx, markTurn), {"state", "detail", "since"}: the
// one the session waited in when a turn woke it, or one team comment recorded during a turn, which goes on
// working until it ends. A Set removes it, as it removes waits_on: a state set after the wait wins, but an agent
// whose question is still open (questions) ends its turn waiting for the answer whatever was set since.
// started: when a developer, a reviewer or a QA agent was launched (team role): the dispatcher wakes it for no
// comment written before.
// state: working (cyan), others (purple: waits on another agent or the checkout), you (yellow: waits on the
// user), stuck (red: dead, failing or silent; the dispatcher tells the tech lead about a stuck developer,
// reviewer or QA agent once per spell), idle (green: a tech lead waiting for work), done (no color, then the
// session goes away; final: nothing moves a done session to another state).
package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/ojson"
)

// TeamState is ${XDG_STATE_HOME:-$HOME/.local/state}/team.
func TeamState() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(os.Getenv("HOME"), ".local", "state")
	}
	return filepath.Join(base, "team")
}

// TeamData is ${XDG_DATA_HOME:-$HOME/.local/share}/team.
func TeamData() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		base = filepath.Join(os.Getenv("HOME"), ".local", "share")
	}
	return filepath.Join(base, "team")
}

// SessionsDir is <team state>/sessions.
func SessionsDir() string { return filepath.Join(TeamState(), "sessions") }

// Dir is the folder of a session.
func Dir(id string) string { return filepath.Join(SessionsDir(), id) }

// File is one file of a session's folder.
func File(id, name string) string { return filepath.Join(SessionsDir(), id, name) }

// Now is the time in epoch seconds, as date +%s.
func Now() int64 { return clock.Unix() }

// Want writes one file of a session's folder in one step, its value and a newline, so the hooks module never
// reads half of it. It makes the folder.
func Want(id, file, value string) error {
	if err := os.MkdirAll(Dir(id), 0o755); err != nil {
		return err
	}
	p := File(id, file)
	return fsx.WriteAtomic(p, p+".tmp", value+"\n")
}

// Status is the session's status, an empty object when it has none or it cannot be read.
func Status(id string) *ojson.Object {
	b, err := os.ReadFile(File(id, "status"))
	if err != nil {
		return ojson.New()
	}
	o, err := ojson.Parse(b)
	if err != nil {
		return ojson.New()
	}
	return o
}

// ReadStatus is the session's status and whether there is one that reads as a JSON object.
func ReadStatus(id string) (*ojson.Object, bool) {
	b, err := os.ReadFile(File(id, "status"))
	if err != nil {
		return nil, false
	}
	o, err := ojson.Parse(b)
	if err != nil {
		return nil, false
	}
	return o, true
}

// Field is one field of the session's status as jq -r prints it, "" when absent, null or unreadable.
func Field(id, key string) string { return Status(id).String(key) }

// StatusSet changes a session's status in one step, where its folder is: it never makes one (team role does),
// so a session already removed, or one outside the team, gets none. A status that cannot be read is left as it
// is.
func StatusSet(id string, change func(*ojson.Object)) {
	if id == "" || !fsx.IsDir(Dir(id)) {
		return
	}
	p := File(id, "status")
	o := ojson.New()
	if b, err := os.ReadFile(p); err == nil {
		if strings.TrimSpace(string(b)) == "" {
			// jq reads no value from an empty file and writes none back.
			_ = fsx.WriteAtomic(p, p+"."+strconv.Itoa(os.Getpid())+".tmp", "") // as jq left it: empty
			return
		}
		parsed, err := ojson.Parse(b)
		if err != nil {
			return
		}
		o = parsed
	}
	change(o)
	_ = fsx.WriteAtomic(p, p+"."+strconv.Itoa(os.Getpid())+".tmp", string(ojson.Marshal(o))+"\n") // a status that cannot be written stays as it was, as with jq
}

// Num is a whole number as a JSON number.
func Num(n int64) json.Number { return json.Number(strconv.FormatInt(n, 10)) }

// Set sets the session's state and what it means in a few words; `since` moves only when one of the two
// changes. Whom it waited on goes, and so does the wait a turn's end would put back (resume_to): a new wait
// records its own (team comment). Done is final: a done session stays done whatever is set after it (a comment
// it still writes, a hook), so the dispatcher removes it as team done announces.
func Set(id, s, d string) {
	now := Now()
	StatusSet(id, func(o *ojson.Object) {
		cur, _ := o.Get("state").(string)
		if o.Get("state") != nil && cur == "done" && s != "done" {
			return
		}
		curDetail, isString := o.Get("detail").(string)
		if o.Get("state") == nil || cur != s || !isString || curDetail != d {
			o.Set("since", Num(now))
		}
		o.Set("state", s)
		o.Set("detail", d)
		o.Del("waits_on")
		o.Del("resume_to")
	})
}

// Stages are the steps of an issue's work, in their order, as a session's `stage` names them.
var Stages = []string{"in progress", "testing", "code review", "QA", "pushing", "CI"}

// SetStage sets the session's stage, where its folder is (StatusSet).
func SetStage(id, stage string) {
	StatusSet(id, func(o *ojson.Object) { o.Set("stage", stage) })
}

// CommentedOn records that the session wrote on that issue's thread (an issue and the pull requests that close
// it), to that address (empty for a note): one line of `commented`, <time> <issue> <to>. A wake for a comment
// it answered since is dropped, unless the tech lead wrote it to another session (hooks/sessions.tsx
// isAnswered). Nothing outside a team session.
func CommentedOn(id, issue, to string) {
	if id == "" || !fsx.IsDir(Dir(id)) {
		return
	}
	_ = fsx.Append(File(id, "commented"), strconv.FormatInt(Now(), 10)+"\t"+issue+"\t"+to+"\n") // as the shell's >> left it when it failed: nothing
}

// Alive tells whether the session's heartbeat (hooks/sessions.tsx, every minute) is at most 3 minutes old.
func Alive(id string) bool {
	at, ok := fsx.Number(File(id, "alive"))
	return ok && Now()-at <= 180
}

// InTurn tells whether a turn of the session runs: its `idle` file is there and empty (hooks/sessions.tsx empties
// it when a turn starts and writes the time when one ends). With no `idle` file, as in a session whose role was
// written after its turn started, it is between turns.
func InTurn(id string) bool {
	p := File(id, "idle")
	return fsx.IsFile(p) && !fsx.NonEmpty(p)
}

// WaitingInChat tells whether an agent's last turn ended asking something in its own chat (team hook asks) and
// no turn has started since (hooks/sessions.tsx empties `idle` when one does).
func WaitingInChat(id string) bool {
	return fsx.IsFile(File(id, "asked")) && fsx.NonEmpty(File(id, "idle"))
}

// NewestPlugin is the folder of the newest version of the plugin installed on that Claude Code account (none
// named: ~/.claude), "" when none is. A version folder marked `.orphaned_at` is not installed: Claude Code marks
// the previous version's folder so when it updates or uninstalls the plugin, and removes it 14 days later, so
// after a rollback the newer folder left behind would otherwise be the newest.
func NewestPlugin(configDir string) string {
	if configDir == "" {
		configDir = filepath.Join(os.Getenv("HOME"), ".claude")
	}
	var found []string
	for _, v := range fsx.Glob(filepath.Join(configDir, "plugins", "cache", "team", "team", "*")) {
		if fsx.IsDir(v) && !fsx.Exists(filepath.Join(v, ".orphaned_at")) {
			found = append(found, v)
		}
	}
	if len(found) == 0 {
		return ""
	}
	sort.SliceStable(found, func(i, j int) bool { return VersionLess(found[i], found[j]) })
	return found[len(found)-1]
}

// RepoDir is the state folder of a repository by its key (owner_name).
func RepoDir(key string) string { return filepath.Join(TeamState(), "repos", key) }

// Key is the key of a repository <owner>/<name>: owner_name.
func Key(full string) string { return strings.ReplaceAll(full, "/", "_") }
