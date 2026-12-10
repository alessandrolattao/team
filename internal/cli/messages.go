package cli

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/messages"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// The messages between the team's sessions that travel between the machines of the cluster, not on GitHub: the
// questions to the tech lead and its answers, and what a reviewer and its developer say each other. The sender's
// command keeps the message in this machine's store (messages.db) and asks the daemon here to deliver it; the
// daemon of each machine that has its recipient keeps it in its own store and writes the session's wake line,
// as the cycle does for a GitHub comment.

// deliverWait is how long a command waits for the daemon to deliver a message: a stream to each machine of its
// recipient.
const deliverWait = time.Minute

// overP2P tells whether a message of a session (its role, and its issue for an agent) to that address travels
// between the machines: to the tech lead from a developer, a reviewer or a QA agent; from the tech lead to a
// developer, a reviewer or a QA agent; between a reviewer and the developer of its issue. Any other stays a
// GitHub comment: to the user, to another repository's tech lead, a QA agent's to its developer and back, a
// spike's, one written outside a session.
func overP2P(role, issue, address string) bool {
	switch role {
	case "dev", "review", "qa":
		if address == "tech lead" {
			return true
		}
	case "tech-lead":
		return recipientWithIssue.MatchString(address)
	}
	return (role == "review" && address == "dev #"+issue) || (role == "dev" && address == "review #"+issue)
}

// storeOpen opens this machine's store of messages.
func storeOpen() (*messages.Store, error) { return messages.Open(messages.Path(state.TeamState())) }

// keepMessage keeps a message in this machine's store, undelivered: the daemon here delivers it at its next
// round, every 10 seconds, or once it runs.
func keepMessage(m messages.Message) error {
	st, err := storeOpen()
	if err != nil {
		return err
	}
	err = st.Add(m)
	if cerr := st.Close(); err == nil {
		err = cerr
	}
	return err
}

// sendMessage keeps a message in this machine's store and asks the daemon here to deliver it now. The answer
// says where it went or what it waits for; a daemon that does not answer delivers it once it runs.
func sendMessage(m messages.Message) (reply, error) {
	if err := keepMessage(m); err != nil {
		return reply{}, err
	}
	ans, err := askDaemon(request{Op: "deliver", ID: m.ID}, deliverWait)
	if err != nil {
		return reply{Waits: true, Text: "waits on this machine until its daemon runs: team daemon status says how it stands"}, nil
	}
	return ans, nil
}

// newMessage is a message of this session to that address, about that issue of the repository, written now.
func newMessage(r *repo.Repo, issue, from, to, body string, fyi bool) (messages.Message, error) {
	id, err := messages.NewID()
	if err != nil {
		return messages.Message{}, err
	}
	return messages.Message{ID: id, Repo: r.Full, Issue: issue, Sender: from, Recipient: to, FYI: fyi, Body: body, Created: clock.Unix()}, nil
}

// messagesCmd prints an issue's conversation between the team's sessions: the messages this machine's store
// has and those the other machines of the cluster that are on have, merged by id, in the order they were
// written. For the tech lead, the agents (a message's wake carries its first line only) and the user's review.
//
//	team messages <issue-or-pr>
//
// Each message: `<when> · <from> → <to>[ · fyi] · <id>`, then its text, a blank line between two. The machines
// that could not be asked are said on the error output.
func messagesCmd(io run.IO, args []string) error {
	const prog = "team messages"
	target, err := need(io, prog, args, 0, "issue or pull request number")
	if err != nil {
		return err
	}
	if !issueNum.MatchString(target) || len(args) > 1 {
		return io.Fail(2, "usage: "+prog+" <issue-or-pr>")
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	issue := r.ThreadOf(target)
	var all []messages.Message
	if st, err := storeOpen(); err != nil {
		io.Errln("this machine's messages cannot be read: " + err.Error())
	} else {
		mine, err := st.Of(r.Full, issue)
		if err != nil {
			io.Errln("this machine's messages cannot be read: " + err.Error())
		}
		all = append(all, mine...)
		_ = st.Close() // only read
	}
	if ans, err := askDaemon(request{Op: "messages", Repo: r.Full, Issue: issue}, deliverWait); err != nil {
		io.Errln("the other machines' messages are not here: " + noDaemon(err))
	} else {
		all = append(all, ans.Messages...)
		if ans.Text != "" {
			io.Errln(ans.Text)
		}
	}
	all = mergeMessages(all)
	if len(all) == 0 {
		io.Println("no message between the team's sessions on #" + issue)
		return nil
	}
	for i, m := range all {
		if i > 0 {
			io.Println("")
		}
		head := time.Unix(m.Created, 0).Format("2006-01-02 15:04") + " · " + m.Sender + " → " + m.Recipient
		if m.FYI {
			head += " · fyi"
		}
		io.Println(head + " · " + m.ID)
		io.Println(strings.TrimRight(strings.ReplaceAll(m.Body, "\r", ""), "\n"))
	}
	return nil
}

// mergeMessages are the messages once each, by id, in the order they were written: by time, the order each
// machine had them kept within a second.
func mergeMessages(all []messages.Message) []messages.Message {
	seen := map[string]bool{}
	out := make([]messages.Message, 0, len(all))
	for _, m := range all {
		if !seen[m.ID] {
			seen[m.ID] = true
			out = append(out, m)
		}
	}
	slices.SortStableFunc(out, func(a, b messages.Message) int { return cmp.Compare(a.Created, b.Created) })
	return out
}
