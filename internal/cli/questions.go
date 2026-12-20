package cli

import (
	"slices"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/state"
)

// The questions between the sessions of the team, and what answers one: a later comment of its addressee to the
// one who asked, on the same thread. A note is written to nobody, and an --fyi that crossed the question (crossed)
// was written without it: neither answers. team mentions applies it to what waits for the tech lead; an agent (any
// session but a tech lead) to what it asked, which it waits on until it is answered (hooks/sessions.tsx openOf).
// A note of the plugin's that an agent is stuck waits for the tech lead only while that agent is (stuckNoteOver).

// crossing is how long after a question, in seconds, an --fyi may have been written by someone who had not read it.
const crossing = 60

// crossed tells whether a comment written at that time crossed the question asked at asked, its link link: an
// --fyi less than crossing seconds after it, with the question not shown yet to its writer by the plugin (seen).
func crossed(isFyi bool, written, asked int64, link string, seen map[string]int64) bool {
	if !isFyi || written-asked >= crossing {
		return false
	}
	at, shown := seen[link]
	return !shown || at >= written
}

// question is one line of a session's `questions`: when it asked, on which thread, whom, the comment's link and
// its first line.
type question struct {
	time                  int64
	issue, to, link, text string
}

// recordQuestion adds to the session's `questions` one it asked now on GitHub (team comment without --fyi, or a
// question left in its chat that team dispatch posts). Nothing for a tech lead, or outside a team session.
func recordQuestion(id, issue, to, link, text string) {
	if id == "" || !fsx.IsDir(state.Dir(id)) || fsx.Read(state.File(id, "role")) == "tech-lead" {
		return
	}
	line := strings.Join([]string{strconv.FormatInt(state.Now(), 10), issue, to, link, flattened.Replace(text)}, "\t")
	_ = fsx.Append(state.File(id, "questions"), line+"\n") // not recorded, the session waits as its state says
}

// waitOn is the detail of a session that waits for the answer to a question: whom it waits for, and its first line.
func waitOn(to, text string) string { return "waits for " + to + ": " + text }

// answeredBy tells whether the comment, one of the session's `wake`, answers the question.
func (q question) answeredBy(c wakeComment, seen map[string]int64) bool {
	return c.author == q.to && c.issue == q.issue && c.kind != kindNote && c.time > q.time &&
		!crossed(c.kind == kindFyi, c.time, q.time, q.link, seen)
}

// openQuestions are the questions of the session that no comment written to it answers yet, in the order asked.
// What the plugin showed the tech lead is known on the tech lead's machine only: anywhere else a question counts as
// not shown.
func openQuestions(id string) []question {
	var asked []question
	for _, line := range strings.Split(fsx.Read(state.File(id, "questions")), "\n") {
		if f := strings.SplitN(line, "\t", 5); len(f) == 5 {
			asked = append(asked, question{wakeNumber(f[0]), f[1], f[2], f[3], f[4]})
		}
	}
	if len(asked) == 0 {
		return nil
	}
	seen := seenBy(state.Field(id, "repo"))
	var comments []wakeComment
	for _, line := range wakeLines(id) {
		if c, ok := wakeCommentOf(line); ok {
			comments = append(comments, c)
		}
	}
	return slices.DeleteFunc(asked, func(q question) bool {
		return slices.ContainsFunc(comments, func(c wakeComment) bool { return q.answeredBy(c, seen) })
	})
}

// linkOf is the link of the comment GitHub answers a write with, "" when it gives none.
func linkOf(answer string) string {
	o, err := ojson.Parse([]byte(answer))
	if err != nil {
		return ""
	}
	return o.String("html_url")
}

// stuckNote opens the line of a comment the plugin writes to the tech lead, in an agent's name, when the agent is
// stuck (tellStuck): `<stuckNote><address> is stuck on <machine>, <cause>.`
const stuckNote = "Written by the plugin, not by the agent: "

// agentState is a session's state and since when it has been in it (epoch seconds).
type agentState struct {
	state string
	since int64
}

// statesOf are the states of the repository's sessions, by address ("dev #42"), as the machines' presences give
// them: none of a gone machine, nor of a dead session.
func statesOf(ms []listed, full string) map[string][]agentState {
	states := map[string][]agentState{}
	for _, m := range ms {
		if m.Status == cluster.Away || m.Presence == nil {
			continue
		}
		for _, r := range m.Presence.Repos {
			if !strings.EqualFold(r.Repo, full) {
				continue
			}
			for _, s := range r.Sessions {
				if !s.Dead {
					address := s.Role + " #" + s.Issue
					states[address] = append(states[address], agentState{s.State, s.Since})
				}
			}
		}
	}
	return states
}

// agentStates are the states of the repository's developers, reviewers and QA agents, by address: on every
// machine of the cluster, from the presences the daemon here knows; with no daemon answering at once (not waited
// for while it restarts), this machine's.
func agentStates(r *repo.Repo) map[string][]agentState {
	if c, err := dialDaemon(); err == nil {
		if ans, err := askOn(c, request{Op: "list"}, nudgeAsk); err == nil {
			return statesOf(ans.Machines, r.Full)
		}
	}
	states := map[string][]agentState{}
	for _, kind := range []string{"dev", "review", "qa"} {
		for _, id := range r.SessionsOf(kind, "") {
			st := state.Status(id)
			since, _ := st.Int("since")
			address := repo.AddressOfStatus(st)
			states[address] = append(states[address], agentState{st.String("state"), since})
		}
	}
	return states
}

// stuckNoteOver tells whether the comment is a note of the plugin that an agent is stuck, and that agent is stuck
// no longer: a session of its address that works or waits again (working, others, you), in that state since the
// note or after it.
func stuckNoteOver(m *mention, states map[string][]agentState) bool {
	if m.from == nil || !strings.HasPrefix(m.text, stuckNote+*m.from+" is stuck on ") {
		return false
	}
	return slices.ContainsFunc(states[*m.from], func(a agentState) bool {
		return slices.Contains([]string{"working", "others", "you"}, a.state) && a.since >= m.time
	})
}
