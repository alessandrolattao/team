package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/messages"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// request is what a team command asks the daemon on its socket, and what a daemon asks another one on
// /team/control/1: the cluster's machines (list), a pause or a resume of a machine, the members list read again
// (members), a start the user asked for (start), the delivery of a message written here (deliver), the
// messages of an issue (messages: the other machines' on the socket, a machine's own on /team/control/1).
type request struct {
	Op      string `json:"op"`
	Machine string `json:"machine,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Issue   string `json:"issue,omitempty"`
	On      string `json:"on,omitempty"`
	ID      string `json:"id,omitempty"`
}

// reply is the daemon's answer: whether it was done, whether a start or a message waits for its machine (for a
// message, Nobody while no machine has its recipient), what to say, for list the machines, for messages the
// messages.
type reply struct {
	OK       bool               `json:"ok"`
	Waits    bool               `json:"waits,omitempty"`
	Nobody   bool               `json:"nobody,omitempty"`
	Text     string             `json:"text"`
	Machines []listed           `json:"machines,omitempty"`
	Messages []messages.Message `json:"messages,omitempty"`
}

// listed is one machine of the cluster as team cluster list shows it and cluster.json keeps it.
type listed struct {
	Machine   string            `json:"machine"`
	Peer      string            `json:"peer"`
	Status    string            `json:"status"` // on, paused or gone
	Since     int64             `json:"since,omitempty"`
	Here      bool              `json:"here,omitempty"`
	Scheduler bool              `json:"scheduler,omitempty"`
	Issues    []string          `json:"issues,omitempty"` // its developers' issues, <repo>#<n>
	Presence  *cluster.Presence `json:"presence,omitempty"`
}

// assignment is what the scheduler asks the machine it places an issue on, on /team/assign/1: start its
// developer. A start the user asked for (requested) needs the issue open, not taken; any other needs it
// workable.
type assignment struct {
	Repo      string `json:"repo"`
	Issue     string `json:"issue"`
	Requested bool   `json:"requested,omitempty"`
}

// daemonState is the running daemon.
type daemonState struct {
	io   run.IO
	ctx  context.Context
	name string
	me   string
	node *cluster.Node
	gate *cluster.Gater
	born time.Time // when it started

	logMu sync.Mutex
	log   *os.File

	mu       sync.Mutex
	members  []cluster.Member
	joined   bool
	agents   map[string][]*ojson.Object // the agent lists, by account
	roots    map[string]string          // folder -> main checkout
	placed   map[string]time.Time       // issues placed lately, by <repo>#<n>
	refused  cluster.Refusals           // the machines that refused an issue lately, or lost its take
	cloning  map[string]*sync.Mutex     // one clone at a time per repository
	knownWas string
	leftOut  string // the repositories the scheduler last left out, the account unable to push to them

	startsMu sync.Mutex
	handing  sync.Mutex // held while the starts waiting are handed to the scheduler
	starting sync.Mutex // held while a developer starts on this machine
	announce chan struct{}

	storeMu    sync.Mutex
	messages   *messages.Store // this machine's store of messages, once opened
	delivering sync.Mutex      // held while messages written here are delivered
}

// say writes a line in the daemon's log, with the time.
func (d *daemonState) say(line string) {
	d.logMu.Lock()
	defer d.logMu.Unlock()
	_, _ = d.log.WriteString(clock.Now().Format("2006-01-02 15:04:05") + " " + line + "\n") // a log that cannot be written loses the line
}

// daemonRun is the daemon itself.
func daemonRun(io run.IO) error {
	// Not one of the sessions, nor on any account: each repository's work runs on its own account.
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); proc.IsClaudeVar(name) {
			_ = os.Unsetenv(name) // as unset, which cannot fail on a name the environment has
		}
	}
	if err := os.MkdirAll(clusterDir(), 0o700); err != nil {
		return io.Fail(1, err.Error())
	}
	lock, err := os.OpenFile(clusterFile("daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return io.Fail(1, err.Error())
	}
	defer func() { _ = lock.Close() }() // the lock goes with the process either way
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return io.Fail(1, "the daemon already runs on this machine (pid "+fsx.Read(clusterFile("daemon.pid"))+")")
	}
	logPath := clusterFile("daemon.log")
	if fsx.IsFile(logPath) {
		keepLast(logPath, 1000)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return io.Fail(1, err.Error())
	}
	defer func() { _ = logFile.Close() }() // what was written is written
	me := strconv.Itoa(os.Getpid())
	if err := fsx.Write(clusterFile("daemon.pid"), me+"\n"); err != nil {
		return io.Fail(1, err.Error())
	}
	defer func() {
		if fsx.Read(clusterFile("daemon.pid")) == me {
			_ = os.Remove(clusterFile("daemon.pid")) // gone already is fine
		}
	}()
	_ = fsx.Write(clusterFile("daemon.version"), Version+"\n") // the board shows no version then
	ctx, stop := signal.NotifyContext(io.Context(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	d := &daemonState{io: io, ctx: ctx, name: machineHost(), born: clock.Now(), log: logFile, agents: map[string][]*ojson.Object{},
		roots: map[string]string{}, placed: map[string]time.Time{}, refused: cluster.Refusals{}, cloning: map[string]*sync.Mutex{}, announce: make(chan struct{}, 1)}
	if err := d.start(); err != nil {
		d.say("the daemon did not start: " + err.Error())
		return io.Fail(1, "the daemon did not start: "+err.Error())
	}
	defer func() { _ = d.node.Host.Close() }() // the process ends either way
	defer func() {
		if st := d.store(); st != nil {
			_ = st.Close() // the process ends either way
		}
	}()
	d.stopDispatchers()
	sock, err := d.listen()
	if err != nil {
		d.say("the commands cannot reach the daemon: " + err.Error())
	} else {
		defer func() { _ = sock.Close() }() // the process ends either way
	}
	go d.presenceLoop()
	return d.cycles()
}

// start makes this machine's node: its key, its host behind the gater, its presences, its discovery, its
// streams; and its entry on the members list.
func (d *daemonState) start() error {
	key, err := cluster.LoadKey(clusterFile("key"))
	if err != nil {
		return err
	}
	if d.me, err = cluster.PeerOf(key); err != nil {
		return err
	}
	port := cluster.Port
	if p := os.Getenv("TEAM_PORT"); p != "" {
		if port, err = strconv.Atoi(p); err != nil {
			return errors.New("TEAM_PORT is not a port: " + p)
		}
	}
	d.gate = cluster.NewGater(cluster.LocalLAN(os.Getenv("TEAM_LOOPBACK") == "on"))
	h, err := cluster.NewHost(key, port, d.gate)
	if err != nil {
		return err
	}
	if d.node, err = cluster.Join(d.ctx, h, d.gate.Allowed, d.say); err != nil {
		_ = h.Close() // the error to tell is the one above
		return err
	}
	static, err := cluster.ParsePeers(os.Getenv("TEAM_PEERS"))
	if err != nil {
		return err
	}
	d.node.AddStatic(static)
	d.node.AddKnown(cluster.ReadKnown(clusterFile("peers.json")))
	// A machine that connects is told this one's presence right away, not at the next round: a second later,
	// once the two have told each other the topics they follow.
	h.Network().Notify(&network.NotifyBundle{ConnectedF: func(network.Network, network.Conn) {
		go func() {
			if clock.Sleep(d.ctx, time.Second) == nil {
				d.announceNow()
			}
		}()
	}})
	d.node.Handle(d.ctx, cluster.AssignProtocol, d.onAssign)
	d.node.Handle(d.ctx, cluster.ControlProtocol, d.onControl)
	d.node.Handle(d.ctx, cluster.MessageProtocol, d.onMessage)
	if os.Getenv("TEAM_MDNS") != "off" {
		if _, err := d.node.FindByMDNS(d.ctx); err != nil {
			d.say("mDNS does not run, only the known addresses are dialled: " + err.Error())
		}
	}
	var addrs []string
	for _, a := range h.Addrs() {
		addrs = append(addrs, a.String())
	}
	d.say("team " + Version + " on " + d.name + ", peer " + d.me + ", listening on " + strings.Join(addrs, " "))
	d.refreshMembers()
	return nil
}

// api is GitHub's REST API through gh, tried again on a 5xx.
func api(args ...string) proc.Result { return gh.Rest("", args...) }

// refreshMembers reads the members list again: the gater lets only them through, the others are disconnected
// and forgotten. Until this machine is on it (a GitHub that cannot be reached), it tries to add itself.
func (d *daemonState) refreshMembers() {
	d.mu.Lock()
	joined := d.joined
	d.mu.Unlock()
	if !joined {
		if err := cluster.AddMember(api, cluster.Member{Machine: d.name, Peer: d.me}); err != nil {
			d.say("this machine is not on the members list yet: " + err.Error())
		} else {
			d.mu.Lock()
			d.joined = true
			d.mu.Unlock()
			d.say("on the members list as " + d.name)
		}
	}
	_, members, err := cluster.ReadMembers(api)
	if err != nil {
		d.say("the members list cannot be read: " + err.Error())
		return
	}
	var ids []peer.ID
	for _, m := range members {
		if id, err := peer.Decode(m.Peer); err == nil && m.Peer != d.me {
			ids = append(ids, id)
		}
	}
	d.gate.Allow(ids)
	d.node.Disconnect()
	d.node.Table.Forget(func(id string) bool {
		return id == d.me || slices.ContainsFunc(members, func(m cluster.Member) bool { return m.Peer == id })
	})
	d.mu.Lock()
	d.members = members
	d.mu.Unlock()
}

// memberPeers are the other members' peer IDs.
func (d *daemonState) memberPeers() []peer.ID {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []peer.ID
	for _, m := range d.members {
		if id, err := peer.Decode(m.Peer); err == nil && m.Peer != d.me {
			out = append(out, id)
		}
	}
	return out
}

// stopDispatchers stops the per-repository dispatchers of an older version still running here: the daemon
// does their work now.
func (d *daemonState) stopDispatchers() {
	for _, f := range fsx.Glob(filepath.Join(state.TeamState(), "repos", "*", "dispatcher.pid")) {
		if pid, ok := fsx.Number(f); ok && pidAlive(int(pid)) {
			if p, err := os.FindProcess(int(pid)); err == nil && p.Signal(syscall.SIGTERM) == nil {
				d.say("stopped the dispatcher of " + filepath.Base(filepath.Dir(f)) + " (pid " + strconv.FormatInt(pid, 10) + "): the daemon does its work")
			}
		}
		_ = os.Remove(f) // gone already is fine
	}
}

// announceNow has the presence loop announce at once.
func (d *daemonState) announceNow() {
	select {
	case d.announce <- struct{}{}:
	default:
	}
}

// presenceLoop announces this machine's presence every 10 seconds (and at once when asked), dials the members
// not connected, writes cluster.json and the known addresses, and tries again the messages waiting here.
func (d *daemonState) presenceLoop() {
	for {
		d.mu.Lock()
		repos := localRepos(d.roots)
		agents := d.agents
		d.mu.Unlock()
		p := presenceOf(d.name, repos, agents)
		if err := d.node.Announce(d.ctx, p); err != nil && d.ctx.Err() == nil {
			d.say("presence not announced: " + err.Error())
		}
		go d.node.Dial(d.ctx, d.memberPeers(), 5*time.Second)
		d.writeCluster()
		// The messages waiting here: a machine of their recipients may be back.
		go d.deliverPending()
		// The next round: after cluster.Every, or at once when asked.
		round, next := context.WithCancel(d.ctx)
		go func() {
			select {
			case <-d.announce:
				next()
			case <-round.Done():
			}
		}()
		_ = clock.Sleep(round, cluster.Every) // ended early by a request, or by the daemon's end, checked below
		next()
		if d.ctx.Err() != nil {
			return
		}
	}
}

// machines are the members as this machine sees them: each known one with its last presence, and the ones on
// the list never heard, gone; the scheduler's machine marked.
func (d *daemonState) machines() []listed {
	seen := d.node.Table.All()
	sched, _ := cluster.SchedulerOf(seen)
	var out []listed
	for _, s := range seen {
		p := s.Presence
		l := listed{Machine: s.Machine, Peer: s.Peer, Status: s.Status, Since: s.Since.Unix(), Here: s.Peer == d.me,
			Scheduler: s.Peer == sched.Peer, Presence: &p}
		for _, r := range p.Repos {
			_, short, _ := strings.Cut(r.Repo, "/")
			for _, x := range r.Sessions {
				if x.Role == "dev" {
					l.Issues = append(l.Issues, short+"#"+x.Issue)
				}
			}
		}
		out = append(out, l)
	}
	d.mu.Lock()
	members := d.members
	d.mu.Unlock()
	for _, m := range members {
		if !slices.ContainsFunc(out, func(l listed) bool { return l.Peer == m.Peer }) {
			out = append(out, listed{Machine: m.Machine, Peer: m.Peer, Status: cluster.Away})
		}
	}
	slices.SortFunc(out, func(a, b listed) int { return strings.Compare(a.Machine, b.Machine) })
	return out
}

// writeCluster writes cluster.json in one step: the members with their presence, the scheduler's machine.
func (d *daemonState) writeCluster() {
	ms := d.machines()
	sched := ""
	for _, m := range ms {
		if m.Scheduler {
			sched = m.Machine
		}
	}
	doc := map[string]any{"updated": clock.Unix(), "here": d.name, "scheduler": sched, "members": ms}
	if err := cluster.WriteJSON(clusterFile("cluster.json"), doc); err != nil {
		d.say("cluster.json not written: " + err.Error())
	}
	known := d.node.Known()
	if b, err := json.Marshal(known); err == nil && len(known) > 0 && string(b) != d.knownWas {
		if cluster.WriteJSON(clusterFile("peers.json"), known) == nil {
			d.knownWas = string(b)
		}
	}
}

// cycles is the daemon's minute (DAEMON_CYCLE, in seconds, for the tests): the members list, every
// repository's cycle here, the starts waiting (handed to the scheduler beside it), the messages waiting here for
// an agent of a closed issue (dropped), and the scheduler when this machine runs it, once it has heard the
// others.
func (d *daemonState) cycles() error {
	path := self()
	for {
		alive := func() { _ = fsx.Write(clusterFile("daemon.alive"), strconv.FormatInt(clock.Unix(), 10)+"\n") } // the next cycle writes it again
		alive()
		// A newer binary at its own path (an update installed it): the service starts it again.
		if disk := proc.Run("", path, "version").Out(); disk != "" && state.Newer(disk, Version) {
			d.say("now on team " + disk + ": the service starts it")
			return nil
		}
		d.refreshMembers()
		d.repoCycles()
		alive()
		d.handStarts(d.sendStarts)
		d.dropClosed()
		if s, ok := cluster.SchedulerOf(d.node.Table.All()); ok && s.Peer == d.me && d.heardOthers() {
			d.schedule()
		}
		if clock.Sleep(d.ctx, envSeconds("DAEMON_CYCLE", 60)) != nil {
			return nil
		}
	}
}

// heardOthers tells whether the daemon has run for one presence expiry (cluster.Gone), long enough to hear the
// other machines: before, it sees only itself and would take itself for the scheduler, so machines started
// together would each place every workable issue on themselves.
func (d *daemonState) heardOthers() bool { return clock.Now().Sub(d.born) >= cluster.Gone }

// handStarts runs send, the hand-off of the starts waiting to the scheduler, beside the cycle: a scheduler slow
// or silent never delays the daemon's minute. While one hand-off runs, the next cycles start none; false then.
func (d *daemonState) handStarts(send func()) bool {
	if !d.handing.TryLock() {
		return false
	}
	go func() {
		defer d.handing.Unlock()
		send()
	}()
	return true
}

// repoCycles runs today's cycle (team dispatch) of each repository with a session here, in its main checkout
// and on its account, and keeps writing the files the board reads of it (dispatcher.alive, dispatcher.version).
func (d *daemonState) repoCycles() {
	d.mu.Lock()
	repos := localRepos(d.roots)
	d.mu.Unlock()
	agents := map[string][]*ojson.Object{}
	for _, r := range repos {
		for _, id := range r.sessions {
			cfg := fsx.Read(state.File(id, "config"))
			if _, ok := agents[cfg]; !ok {
				agents[cfg] = agentsOf(cfg)
			}
		}
	}
	d.mu.Lock()
	d.agents = agents
	d.mu.Unlock()
	names := make([]string, 0, len(repos))
	for full := range repos {
		names = append(names, full)
	}
	slices.Sort(names)
	for _, full := range names {
		r := repos[full]
		dir := state.RepoDir(state.Key(full))
		_ = os.MkdirAll(dir, 0o755) // the writes below tell
		mark := func() {
			_ = fsx.Write(filepath.Join(dir, "dispatcher.alive"), strconv.FormatInt(clock.Unix(), 10)+"\n") // written again at the next cycle
			_ = fsx.Write(filepath.Join(dir, "dispatcher.version"), Version+"\n")                           // written again at the next cycle
		}
		mark()
		out := &lineLog{d: d, prefix: full + ": "}
		if res := (proc.Cmd{Dir: r.root, Env: envOf(r.config), Stdout: out, Stderr: out}).Run(self(), "dispatch"); !res.OK() {
			d.say(full + ": team dispatch exited " + strconv.Itoa(res.Code))
		}
		mark()
	}
}

// lineLog writes what a command prints into the daemon's log, each line with its prefix.
type lineLog struct {
	d      *daemonState
	prefix string
	rest   string
}

func (l *lineLog) Write(b []byte) (int, error) {
	text := l.rest + string(b)
	lines := strings.Split(text, "\n")
	l.rest = lines[len(lines)-1]
	for _, line := range lines[:len(lines)-1] {
		if line != "" {
			l.d.say(l.prefix + line)
		}
	}
	return len(b), nil
}

// listen opens the socket the team commands reach the daemon on (mode 0600): one JSON request and one JSON
// answer per connection.
func (d *daemonState) listen() (net.Listener, error) {
	path := clusterFile("daemon.sock")
	_ = os.Remove(path) // a socket left by a daemon that died; the lock says none runs
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(err, l.Close())
	}
	go func() {
		<-d.ctx.Done()
		_ = l.Close() // ends the loop below
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go d.serve(c)
		}
	}()
	return l, nil
}

// serve answers one command on the socket.
func (d *daemonState) serve(c net.Conn) {
	defer func() { _ = c.Close() }() // answered, or the command went away
	var req request
	if err := json.NewDecoder(c).Decode(&req); err != nil {
		return
	}
	var ans reply
	switch req.Op {
	case "list":
		ans = reply{OK: true, Machines: d.machines()}
	case "pause", "resume":
		ans = d.pauseOrResume(req)
	case "members":
		d.refreshMembers()
		ans = reply{OK: true, Text: "the members list is read again"}
	case "start":
		ans = d.askStart(req, true)
	case "deliver":
		ans = d.deliverAsked(req.ID)
	case "messages":
		ans = d.othersMessages(req)
	default:
		ans = reply{Text: "unknown request " + req.Op}
	}
	_ = json.NewEncoder(c).Encode(ans) // a command gone meanwhile reads nothing
}

// pauseOrResume pauses or resumes a machine: this one, or another one through /team/control/1.
func (d *daemonState) pauseOrResume(req request) reply {
	if req.Machine == "" || req.Machine == d.name {
		return d.setPaused(req.Op == "pause")
	}
	for _, m := range d.machines() {
		if m.Machine != req.Machine {
			continue
		}
		if m.Status == cluster.Away {
			return reply{Text: req.Machine + " is gone: it cannot be told now"}
		}
		id, err := peer.Decode(m.Peer)
		if err != nil {
			return reply{Text: err.Error()}
		}
		ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
		defer cancel()
		var ans reply
		if err := d.node.Ask(ctx, id, cluster.ControlProtocol, request{Op: req.Op}, &ans); err != nil {
			return reply{Text: req.Machine + " does not answer: " + err.Error()}
		}
		return ans
	}
	return reply{Text: "no machine " + req.Machine + " in the cluster"}
}

// setPaused pauses or resumes this machine, kept in `paused` across restarts, and announces it at once.
func (d *daemonState) setPaused(paused bool) reply {
	text := d.name + " is on again: it gets new issues"
	var err error
	if paused {
		text = d.name + " is paused: it gets no new issue, its sessions finish their work"
		err = fsx.Write(clusterFile("paused"), strconv.FormatInt(clock.Unix(), 10)+"\n")
	} else if e := os.Remove(clusterFile("paused")); e != nil && !errors.Is(e, os.ErrNotExist) {
		err = e
	}
	if err != nil {
		return reply{Text: err.Error()}
	}
	d.say(text)
	d.announceNow()
	return reply{OK: true, Text: text}
}

// onControl answers a request of another machine on /team/control/1: a pause, a resume, a start the user asked
// for on that machine, for the scheduler, or the messages of an issue this machine has.
func (d *daemonState) onControl(_ context.Context, from peer.ID, raw json.RawMessage) any {
	var req request
	if err := json.Unmarshal(raw, &req); err != nil {
		return reply{Text: "unreadable request"}
	}
	switch req.Op {
	case "pause", "resume":
		d.say(req.Op + " asked by " + d.machineOf(from.String()))
		return d.setPaused(req.Op == "pause")
	case "start":
		return d.requestedStart(req)
	case "messages":
		return d.localMessages(req)
	}
	return reply{Text: "unknown request " + req.Op}
}

// machineOf is the name of the machine of a peer ID, the peer ID itself when it is not known.
func (d *daemonState) machineOf(id string) string {
	for _, m := range d.machines() {
		if m.Peer == id {
			return m.Machine
		}
	}
	return id
}
