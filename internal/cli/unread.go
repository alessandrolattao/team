package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// The comments written to a session that it has not read yet stop the commands that hand its work on (team push,
// team merge, team review request, team qa request): a comment that arrives in the middle of a long turn may
// reach the session only once the turn ends, but it stops the step that cannot be undone.
//
// The daemon appends each comment written to a session to the session's `wake` (team dispatch), one line each:
// time, from ("<author> on #<issue>"), first line, link, then its kind when it has one. The hooks module delivers
// them between turns, and counts the lines it read in `wake-read`; in a turn it appends them to the conversation as
// a note, which a request of the main loop carries: its line in `carried` (<at> <from> <link> <time>) then has the
// time of that request, 0 while it waits for one (hooks/sessions.tsx).

// The kinds of a comment of `wake`: one that asks no answer (team comment --fyi), and one for the record, written
// to nobody (team note). Any other has none.
const (
	kindFyi  = "fyi"
	kindNote = "note"
)

// wakeComment is a GitHub comment of a session's `wake`: its time (epoch seconds, 0 when unknown), from whom and
// on which issue, its first line, its link and its kind.
type wakeComment struct {
	time                                  int64
	from, author, issue, what, link, kind string
}

// text is the comment as a wake gives it: who, on which issue, the first line and the link.
func (c wakeComment) text() string {
	return c.from + ": " + c.what + " (" + c.link + ")"
}

// commentFrom is a wake line's from for a GitHub comment, "<author> on #<issue>".
var commentFrom = regexp.MustCompile(`^(.+) on #(\d+)$`)

// theUser is the author of the comments written on GitHub without a header.
const theUser = "the user"

// wakeNumber is a number as the hooks module reads one from a file: 0 when it is none.
func wakeNumber(text string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// carriedAt is when a request of the main loop carried each comment of the session's `carried`, by link: 0 while
// its note waits for one.
func carriedAt(id string) map[string]int64 {
	at := map[string]int64{}
	for _, line := range strings.Split(fsx.Read(state.File(id, "carried")), "\n") {
		f := strings.Split(line, "\t")
		if len(f) >= 3 && f[2] != "" {
			at[f[2]] = max(wakeNumber(f[0]), 0)
		}
	}
	return at
}

// said is one line of the session's `commented`: when it wrote on GitHub, on which thread, to whom.
type said struct {
	time      int64
	issue, to string
}

func saidBy(id string) []said {
	var out []said
	for _, line := range strings.Split(fsx.Read(state.File(id, "commented")), "\n") {
		if line == "" {
			continue
		}
		f := append(strings.Split(line, "\t"), "", "")
		out = append(out, said{wakeNumber(f[0]), f[1], f[2]})
	}
	return out
}

// seenBy is when each comment first reached the repository's tech lead, by link: the repository's `seen`.
func seenBy(full string) map[string]int64 {
	seen := map[string]int64{}
	for _, line := range strings.Split(fsx.Read(filepath.Join(state.RepoDir(state.Key(full)), "seen")), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 2 || f[1] == "" {
			continue
		}
		if _, ok := seen[f[1]]; !ok {
			if at := wakeNumber(f[0]); at > 0 {
				seen[f[1]] = at
			}
		}
	}
	return seen
}

// isAnswered tells whether the session already answered the comment on GitHub, as the hooks module decides it
// (hooks/sessions.tsx isAnswered). In a tech lead: one of the user's by any later comment of the session on its
// thread; an agent's only by a comment of the session written to that agent on its thread after the comment
// reached the tech lead (seen). In any other session: never the tech lead's; anyone else's by any later comment
// of the session on its thread.
func isAnswered(c wakeComment, by []said, role string, seen map[string]int64) bool {
	if c.time <= 0 {
		return false
	}
	if role != "tech-lead" && c.author == "tech lead" {
		return false
	}
	if role == "tech-lead" && c.author != theUser {
		at, ok := seen[c.link]
		if !ok {
			return false
		}
		for _, s := range by {
			if s.issue == c.issue && s.to == c.author && s.time > at {
				return true
			}
		}
		return false
	}
	for _, s := range by {
		if s.issue == c.issue && s.time > c.time {
			return true
		}
	}
	return false
}

// wakeLines are the lines of the session's `wake`.
func wakeLines(id string) []string {
	var lines []string
	for _, line := range strings.Split(fsx.Read(state.File(id, "wake")), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// wakeCommentOf is a line of `wake` as its GitHub comment; false for one that is none, as the main checkout freed
// for the session.
func wakeCommentOf(line string) (wakeComment, bool) {
	f := append(strings.Split(line, "\t"), "", "", "", "")
	m := commentFrom.FindStringSubmatch(f[1])
	if m == nil || f[3] == "" {
		return wakeComment{}, false
	}
	return wakeComment{time: wakeNumber(f[0]), from: f[1], author: m[1], issue: m[2], what: f[2], link: f[3], kind: f[4]}, true
}

// unreadComments are the GitHub comments of the session's `wake` it has not read yet, in their order: past the
// lines a wake read (`wake-read`), not carried by a request (`carried` with a time), not answered on GitHub
// (isAnswered). A deleted comment is not asked about.
func unreadComments(id string) []wakeComment {
	lines := wakeLines(id)
	read := wakeNumber(fsx.Read(state.File(id, "wake-read")))
	if read < 0 || read > int64(len(lines)) {
		read = 0
	}
	role := fsx.Read(state.File(id, "role"))
	carried := carriedAt(id)
	by := saidBy(id)
	var seen map[string]int64
	if repoName := state.Field(id, "repo"); role == "tech-lead" && repoName != "" {
		seen = seenBy(repoName)
	}
	var out []wakeComment
	for _, line := range lines[read:] {
		c, ok := wakeCommentOf(line)
		if !ok || carried[c.link] > 0 || isAnswered(c, by, role, seen) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// markCarried records the comments printed as carried now in the session's `carried`, as a request of the main
// loop records those it carries: the hooks module then appends no note for them, the wake after the turn does
// not deliver them, and the next run of the command goes on.
func markCarried(id string, printed []wakeComment, now int64) {
	p := state.File(id, "carried")
	links := map[string]bool{}
	for _, c := range printed {
		links[c.link] = true
	}
	var out []string
	known := map[string]bool{}
	for _, line := range strings.Split(fsx.Read(p), "\n") {
		if line == "" {
			continue
		}
		if f := strings.Split(line, "\t"); len(f) >= 3 && links[f[2]] {
			known[f[2]] = true
			if wakeNumber(f[0]) <= 0 {
				f[0] = strconv.FormatInt(now, 10)
				line = strings.Join(f, "\t")
			}
		}
		out = append(out, line)
	}
	for _, c := range printed {
		if !known[c.link] {
			known[c.link] = true
			out = append(out, strconv.FormatInt(now, 10)+"\t"+c.from+"\t"+c.link+"\t"+strconv.FormatInt(max(c.time, 0), 10))
		}
	}
	_ = fsx.WriteAtomic(p, p+"."+strconv.Itoa(os.Getpid())+".tmp", strings.Join(out, "\n")+"\n") // not recorded, the next run prints them again
}

// endWait ends the session's wait when a comment printed is from the one it waits on, as a delivery does
// (hooks/sessions.tsx answered): working, answered by them, with nothing to put back at the turn's end. The wait
// is the one the turn's end puts back (resume_to), else the session's own; a tech lead that asked the user in its
// own chat waits on the user. A comment of the tech lead's written before the wait began does not end it, nor does
// any that leaves an agent's question to them open (openQuestions). A done session waits on nobody.
func endWait(id, role string, printed []wakeComment, now int64) {
	open := openQuestions(id)
	state.StatusSet(id, func(o *ojson.Object) {
		wait := o
		if back, ok := o.Get("resume_to").(*ojson.Object); ok && o.String("state") != "done" {
			wait = back
		}
		isTechLeadAsking := wait.String("state") == "you" && role == "tech-lead"
		isInChat := isTechLeadAsking && o.Get("asked_on") == nil
		waitsOn, isString := o.Get("waits_on").(string)
		switch {
		case isInChat:
			waitsOn = theUser
		case (wait.String("state") == "others" || isTechLeadAsking) && isString:
		default:
			return
		}
		if slices.ContainsFunc(open, func(q question) bool { return q.to == waitsOn }) {
			return
		}
		since, _ := wait.Int("since")
		for _, c := range printed {
			if c.author == waitsOn && (c.author != "tech lead" || c.time > since) {
				o.Set("state", "working")
				o.Set("detail", "answered by "+c.author)
				o.Set("since", state.Num(now))
				o.Del("waits_on")
				o.Del("resume_to")
				return
			}
		}
	})
}

// stopOnUnread stops the command when the session that runs it has comments written to it that it has not read
// yet (unreadComments): it prints them, as a wake gives them, records them as read (markCarried, endWait), and
// ends with status 1, refusal its first word (NOT PUSHED) and again the command to run again once they are read.
// Outside a team session, or with nothing unread, it does nothing.
func stopOnUnread(io run.IO, me, refusal, again string) error {
	if me == "" || !fsx.IsDir(state.Dir(me)) {
		return nil
	}
	unread := unreadComments(me)
	if len(unread) == 0 {
		return nil
	}
	now := state.Now()
	markCarried(me, unread, now)
	endWait(me, fsx.Read(state.File(me, "role")), unread, now)
	lines := []string{refusal + ": comments written to you that you have not read yet:"}
	for _, c := range unread {
		lines = append(lines, c.text())
	}
	lines = append(lines, "Read them, and run "+again+" again if it still stands.")
	return io.Fail(1, strings.Join(lines, "\n"))
}
