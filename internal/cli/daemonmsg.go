package cli

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/messages"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/state"
)

// The daemon's side of the messages between the team's sessions (messages.go): it routes each message written
// here to the machines whose presence lists its recipient, delivers it there over /team/msg/1 (here, straight to
// the session's wake), and keeps the ones that machines send here. A message waits while no machine that has
// its recipient is on, and leaves when one is back: the presence loop tries again at each round.

// messageWait is how long the daemon waits for a machine to acknowledge a message.
const messageWait = 15 * time.Second

var (
	messageID = regexp.MustCompile(`^[0-9a-f]{12}$`)
	issueNum  = regexp.MustCompile(`^[0-9]+$`)
	agentAddr = regexp.MustCompile(`^(dev|review|qa) #([0-9]+)$`)
)

// store is this machine's store of messages, opened the first time it is needed; nil when it cannot be, said in
// the log, and tried again next time.
func (d *daemonState) store() *messages.Store {
	d.storeMu.Lock()
	defer d.storeMu.Unlock()
	if d.messages == nil {
		st, err := storeOpen()
		if err != nil {
			d.say("the messages' store cannot be opened: " + err.Error())
			return nil
		}
		d.messages = st
	}
	return d.messages
}

// wakeLine leaves a message for a session, which its hooks module delivers between turns: at is when it was
// written (epoch seconds), from "<author> on #<issue>", text its first line (flattened, at most 200 characters),
// link where it is read whole.
func wakeLine(id, at, from, text, link string) {
	text = flattened.Replace(text)
	if t := []rune(text); len(t) > 200 {
		text = string(t[:200])
	}
	_ = fsx.Append(state.File(id, "wake"), at+"\t"+from+"\t"+text+"\t"+link+"\n") // a session gone meanwhile
}

// recipientsHere are this machine's sessions a message to that address of that repository goes to, as the cycle
// hands a comment: the tech lead, the live one, else the last known; a developer, reviewer or QA agent of that
// issue, every one not done, live or not (a dead one reads it once resumed). agents are the agent lists by
// account.
func recipientsHere(full, address string, agents map[string][]*ojson.Object) []string {
	r := &repo.Repo{Full: full}
	open := func(role, issue string) []string {
		var ids []string
		for _, id := range r.SessionsOf(role, issue) {
			if state.Field(id, "state") != "done" {
				ids = append(ids, id)
			}
		}
		return ids
	}
	if address == "tech lead" {
		all := open("tech-lead", "")
		for _, id := range all {
			if liveIn(id, agents[fsx.Read(state.File(id, "config"))]) {
				return []string{id}
			}
		}
		if len(all) > 0 {
			return all[:1]
		}
		return nil
	}
	if m := agentAddr.FindStringSubmatch(address); m != nil {
		return open(m[1], m[2])
	}
	return nil
}

// wakeHere writes the wake line of a message for each of its recipient's sessions on this machine, but never for
// its sender.
func (d *daemonState) wakeHere(m messages.Message) {
	d.mu.Lock()
	agents := d.agents
	d.mu.Unlock()
	for _, id := range recipientsHere(m.Repo, m.Recipient, agents) {
		if repo.AddressOf(id) == m.Sender {
			continue
		}
		wakeLine(id, itoa(m.Created), m.Sender+" on #"+m.Issue, m.FirstLine(), m.Link())
	}
}

// itoa is an epoch as the wake lines write it.
func itoa(n int64) string { return state.Num(n).String() }

// deliverPending tries again every message written here not delivered yet, one pass at a time: a pass already
// running is left to do it.
func (d *daemonState) deliverPending() {
	if !d.delivering.TryLock() {
		return
	}
	defer d.delivering.Unlock()
	st := d.store()
	if st == nil {
		return
	}
	pending, err := st.Pending()
	if err != nil {
		d.say("the messages waiting cannot be read: " + err.Error())
		return
	}
	for _, m := range pending {
		d.deliver(st, m)
	}
}

// deliverAsked delivers the message a command just wrote here (team comment), and says where it went.
func (d *daemonState) deliverAsked(id string) reply {
	st := d.store()
	if st == nil {
		return reply{Waits: true, Text: "waits on this machine: the daemon cannot open its store of messages (its log says why)"}
	}
	d.delivering.Lock()
	defer d.delivering.Unlock()
	m, ok, err := st.Get(id)
	switch {
	case err != nil:
		return reply{Waits: true, Text: "waits on this machine: " + err.Error()}
	case !ok:
		return reply{Text: "no message " + id + " on this machine"}
	}
	return d.deliver(st, m)
}

// deliver sends a message written here to the machines of its recipient: routed the first time a machine on or
// paused lists it (cluster.RouteTo), then to each of them not reached yet, this one straight to the session's
// wake. The answer says where it went (OK once every machine has it) and what it waits for (Waits, Nobody
// while no machine has its recipient).
func (d *daemonState) deliver(st *messages.Store, m messages.Message) reply {
	if m.Delivered > 0 {
		return reply{OK: true, Text: "delivered"}
	}
	machines := d.node.Table.All()
	targets, err := st.Targets(m.ID)
	if err != nil {
		return reply{Waits: true, Text: "waits on this machine: " + err.Error()}
	}
	if len(targets) == 0 {
		to, ready := cluster.RouteTo(m.Repo, m.Recipient, machines)
		if !ready {
			return reply{Waits: true, Nobody: true, Text: "waits: no machine of the cluster that is on has the " + m.Recipient + " of " + m.Repo + "; it leaves once one has"}
		}
		var peers []string
		for _, s := range to {
			peers = append(peers, s.Peer)
		}
		if err := st.Route(m.ID, peers); err != nil {
			return reply{Waits: true, Text: "waits on this machine: " + err.Error()}
		}
		targets = map[string]int64{}
		for _, p := range peers {
			targets[p] = 0
		}
	}
	peers := make([]string, 0, len(targets))
	for p := range targets {
		peers = append(peers, p)
	}
	slices.Sort(peers)
	status := map[string]string{}
	for _, s := range machines {
		status[s.Peer] = s.Status
	}
	var reached, waits []string
	for _, p := range peers {
		name := d.machineOf(p)
		if targets[p] > 0 {
			reached = append(reached, name)
			continue
		}
		why := ""
		switch {
		case p == d.me:
			d.wakeHere(m)
		case status[p] == "" || status[p] == cluster.Away:
			why = "gone"
		default:
			why = d.sendTo(p, m)
		}
		if why != "" {
			waits = append(waits, name+" ("+why+")")
			continue
		}
		if _, err := st.Reached(m.ID, p, clock.Unix()); err != nil {
			d.say("message " + m.ID + " reached " + name + ", not recorded: " + err.Error())
		}
		reached = append(reached, name)
	}
	text := ""
	if len(reached) > 0 {
		text = "delivered to " + strings.Join(reached, ", ")
	}
	if len(waits) > 0 {
		if text != "" {
			text += "; "
		}
		text += "waits for " + strings.Join(waits, ", ") + ": it leaves once that machine is back"
	}
	return reply{OK: len(waits) == 0, Waits: len(waits) > 0, Text: text}
}

// sendTo sends a message to another machine and waits for its acknowledgment: "" once it has it, else why not.
func (d *daemonState) sendTo(p string, m messages.Message) string {
	id, err := peer.Decode(p)
	if err != nil {
		return err.Error()
	}
	ctx, cancel := context.WithTimeout(d.ctx, messageWait)
	defer cancel()
	var ack reply
	if err := d.node.Ask(ctx, id, cluster.MessageProtocol, m, &ack); err != nil {
		return "does not answer"
	}
	if !ack.OK {
		return ack.Text
	}
	return ""
}

// validMessage tells whether a message that came over the network can be kept and delivered here.
func validMessage(m messages.Message) bool {
	return messageID.MatchString(m.ID) && repo.IsRepoName(m.Repo) && issueNum.MatchString(m.Issue) &&
		(m.Recipient == "tech lead" || agentAddr.MatchString(m.Recipient)) && (m.Sender == "tech lead" || agentAddr.MatchString(m.Sender))
}

// onMessage keeps a message another machine sent here, for a session of this machine, and writes its wake line
// the first time it arrives; it acknowledges it either way, so its sender stops sending it.
func (d *daemonState) onMessage(_ context.Context, from peer.ID, raw json.RawMessage) any {
	var m messages.Message
	if err := json.Unmarshal(raw, &m); err != nil || !validMessage(m) {
		return reply{Text: "unreadable message"}
	}
	st := d.store()
	if st == nil {
		return reply{Text: "the store of messages cannot be opened on " + d.name}
	}
	fresh, err := st.Receive(m, clock.Unix())
	if err != nil {
		return reply{Text: err.Error()}
	}
	if fresh {
		d.wakeHere(m)
		d.say("message " + m.ID + " from " + m.Sender + " of " + m.Repo + "#" + m.Issue + " on " + d.machineOf(from.String()) + " to " + m.Recipient)
	}
	return reply{OK: true, Text: d.name + " has it"}
}

// localMessages answers another machine's request for the messages of an issue this machine has.
func (d *daemonState) localMessages(req request) reply {
	if !repo.IsRepoName(req.Repo) || !issueNum.MatchString(req.Issue) {
		return reply{Text: "unreadable request"}
	}
	st := d.store()
	if st == nil {
		return reply{Text: "the store of messages cannot be opened on " + d.name}
	}
	all, err := st.Of(req.Repo, req.Issue)
	if err != nil {
		return reply{Text: err.Error()}
	}
	return reply{OK: true, Messages: all}
}

// othersMessages are the messages of an issue the other machines on or paused have, asked all at once; the
// answer's text names the ones that did not give theirs.
func (d *daemonState) othersMessages(req request) reply {
	var mu sync.Mutex
	var all []messages.Message
	var missed []string
	var wg sync.WaitGroup
	for _, m := range d.machines() {
		if m.Here || m.Status == cluster.Away {
			continue
		}
		id, err := peer.Decode(m.Peer)
		if err != nil {
			continue
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(d.ctx, messageWait)
			defer cancel()
			var ans reply
			err := d.node.Ask(ctx, id, cluster.ControlProtocol, request{Op: "messages", Repo: req.Repo, Issue: req.Issue}, &ans)
			mu.Lock()
			defer mu.Unlock()
			if err != nil || !ans.OK {
				missed = append(missed, m.Machine)
				return
			}
			all = append(all, ans.Messages...)
		})
	}
	wg.Wait()
	text := ""
	if len(missed) > 0 {
		slices.Sort(missed)
		text = "the messages " + strings.Join(missed, ", ") + " has are not here: it does not answer"
	}
	return reply{OK: true, Messages: all, Text: text}
}

// dropClosed drops the messages waiting here for a developer, reviewer or QA agent whose issue is closed: nobody
// will ever receive them. One to a tech lead is never dropped.
func (d *daemonState) dropClosed() {
	st := d.store()
	if st == nil {
		return
	}
	pending, err := st.Pending()
	if err != nil {
		return
	}
	closed := map[string]bool{}
	for _, m := range pending {
		if !agentAddr.MatchString(m.Recipient) {
			continue
		}
		key := m.Repo + "#" + m.Issue
		is, asked := closed[key]
		if !asked {
			is = gh.Run("", "issue", "view", m.Issue, "-R", m.Repo, "--json", "state", "--jq", ".state").Out() == "CLOSED"
			closed[key] = is
		}
		if !is {
			continue
		}
		if err := st.Drop(m.ID); err != nil {
			d.say("message " + m.ID + " not dropped: " + err.Error())
			continue
		}
		d.say("dropped message " + m.ID + " from " + m.Sender + " to " + m.Recipient + ": " + key + " is closed")
	}
}
