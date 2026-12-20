package cli

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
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

	"github.com/alessandrolattao/team/internal/accounts"
	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/memsync"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// request is what a team command asks the daemon on its socket, and what a daemon asks another one on
// /team/control/1: the cluster's machines (list), a pause or a resume of a machine, the members list read again
// (members), a start the user asked for (start), the nudge of a comment just written to those addresses (nudge,
// on the socket only: daemonnudge.go).
type request struct {
	Op      string   `json:"op"`
	Machine string   `json:"machine,omitempty"`
	Repo    string   `json:"repo,omitempty"`
	Issue   string   `json:"issue,omitempty"`
	On      string   `json:"on,omitempty"`
	To      []string `json:"to,omitempty"`
}

// reply is the daemon's answer: whether it was done, whether a start waits for its machine, what to say, and
// for list the machines.
type reply struct {
	OK       bool     `json:"ok"`
	Waits    bool     `json:"waits,omitempty"`
	Text     string   `json:"text"`
	Machines []listed `json:"machines,omitempty"`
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
	NoTrust   []noTrust         `json:"no_trust,omitempty"` // the repositories without workspace trust there
}

// noTrust is a repository without workspace trust on a machine, and the command that gives it, run there.
type noTrust struct {
	Repo    string `json:"repo"`
	Command string `json:"command"`
}

// noTrustOf are the repositories a machine lists without workspace trust, each with the command that gives it,
// run there (cluster.TrustCommand): for the account a developer of it starts on there, on the main checkout it
// starts it in, as its presence and the known paths (roots) say.
func noTrustOf(p cluster.Presence, roots map[string]string) []noTrust {
	var out []noTrust
	for _, repo := range p.Untrusted {
		if root := p.RootThere(repo, roots); root != "" {
			out = append(out, noTrust{Repo: repo, Command: cluster.TrustCommand(repo, root, p.AccountFor(repo))})
		}
	}
	return out
}

// assignment is what the scheduler asks the machine it places an issue on, on /team/assign/1: start its
// developer. A start the user asked for (requested) needs the issue open, not taken; any other needs it
// workable. One the user forced on that machine (forced: team start-dev --on) starts there while it is paused too.
type assignment struct {
	Repo      string `json:"repo"`
	Issue     string `json:"issue"`
	Requested bool   `json:"requested,omitempty"`
	Forced    bool   `json:"forced,omitempty"`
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

	mu        sync.Mutex
	members   []cluster.Member
	joined    bool
	agents    map[string][]*ojson.Object // the agent lists, by account
	roots     map[string]string          // folder -> main checkout
	accts     accounts.Map               // the accounts file, the last good one read
	good      goodAccounts               // the last good accounts file, kept on disk
	acctErr   string                     // why the accounts file is not used now, "" when it is
	blocked   string                     // why this machine starts nothing (no good accounts file known), "" when it may
	states    []accountState             // how the accounts stand here, at the last cycle
	paths     map[string]cluster.Kept    // each repository's path, the last one announced, a tech lead's first
	before    map[string]listed          // the machines as the previous daemon last wrote them, by peer ID (readBefore)
	cannot    map[string]string          // the repositories whose path this machine cannot host, and why
	untrusted map[string]string          // the repositories without workspace trust here, and why
	mem       *memsync.Syncer            // the accounts' memory sync
	placed    map[string]time.Time       // issues placed lately, by <repo>#<n>
	refused   cluster.Refusals           // the machines that refused an issue lately, or lost its take
	runs      map[string]*oneAtATime     // one run at a time per repository: its cycle or a nudge's reading
	knownWas  string
	leftOut   string // the repositories the scheduler last left out, the account unable to push to them

	startsMu sync.Mutex
	handing  sync.Mutex // held while the starts waiting are handed to the scheduler
	starting sync.Mutex // held while a developer starts on this machine
	announce chan struct{}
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
	// The socket first: a command that connects while the daemon starts waits for its answer, given once it has
	// started. It closes last, as the process ends (its defer runs after every other one but the lock's), so a
	// daemon that stops answers until it ends.
	sock, sockErr := openSocket()
	if sockErr == nil {
		defer func() { _ = sock.Close() }() // the process ends either way
	}
	logPath := clusterFile("daemon.log")
	if fsx.IsFile(logPath) {
		keepLast(logPath, 1000)
	}
	if fsx.IsFile(messagesFile()) {
		keepLast(messagesFile(), 10000)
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
	good := loadGoodAccounts(goodAccountsFile())
	d := &daemonState{io: io, ctx: ctx, name: machineHost(), born: clock.Now(), log: logFile, agents: map[string][]*ojson.Object{},
		roots: map[string]string{}, accts: good.m, good: good, paths: readPaths(), before: readBefore(), cannot: map[string]string{},
		untrusted: map[string]string{}, placed: map[string]time.Time{}, refused: cluster.Refusals{}, runs: map[string]*oneAtATime{},
		announce: make(chan struct{}, 1)}
	if !good.known {
		d.blocked = notReadYet
	}
	if err := d.start(); err != nil {
		d.say("the daemon did not start: " + err.Error())
		return io.Fail(1, "the daemon did not start: "+err.Error())
	}
	defer func() { _ = d.node.Host.Close() }() // the process ends either way
	defer func() {
		stop()            // the memory sync's work in flight ends at once: a stop for an update does not wait for it
		_ = d.mem.Close() // the process ends either way
	}()
	d.stopDispatchers()
	if sockErr != nil {
		d.say("the commands cannot reach the daemon: " + sockErr.Error())
	} else {
		go d.serveOn(sock)
	}
	d.refreshAccounts()
	d.checkPaths()
	d.checkTrust()
	go d.mem.Run(d.ctx)
	go d.presenceLoop()
	return d.cycles()
}

// clusterPort is the port the cluster listens on, TCP and UDP: TEAM_PORT, else cluster.Port.
func clusterPort() (int, error) {
	p := os.Getenv("TEAM_PORT")
	if p == "" {
		return cluster.Port, nil
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		return 0, errors.New("TEAM_PORT is not a port: " + p)
	}
	return port, nil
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
	port, err := clusterPort()
	if err != nil {
		return err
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
	if d.mem, err = memsync.New(memsync.Config{Machine: d.name, Path: clusterFile("memory.json"), Log: d.say, Ask: d.askMemory, Peers: d.memoryPeers}); err != nil {
		_ = h.Close() // the error to tell is the one above
		return err
	}
	d.node.Handle(d.ctx, cluster.AssignProtocol, d.onAssign)
	d.node.Handle(d.ctx, cluster.ControlProtocol, d.onControl)
	d.node.Handle(d.ctx, cluster.NudgeProtocol, d.onNudge)
	d.node.HandleUpTo(d.ctx, cluster.MemoryProtocol, cluster.MaxMemoryMessage, d.onMemory)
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
// not connected, and writes cluster.json and the known addresses.
func (d *daemonState) presenceLoop() {
	for {
		d.mu.Lock()
		repos := localRepos(d.roots, d.accts)
		agents := d.agents
		accts := accountsOf(d.states, d.accts)
		cannot := slices.Sorted(maps.Keys(d.cannot))
		untrusted := slices.Sorted(maps.Keys(d.untrusted))
		d.mu.Unlock()
		p := presenceOf(d.name, repos, agents, accts, cannot, untrusted)
		if err := d.node.Announce(d.ctx, p); err != nil && d.ctx.Err() == nil {
			d.say("presence not announced: " + err.Error())
		}
		go d.node.Dial(d.ctx, d.memberPeers(), 5*time.Second)
		d.mu.Lock()
		cluster.Keep(d.paths, d.node.Table.All())
		d.mu.Unlock()
		d.writeCluster()
		d.mem.Tick(d.ctx)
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

// machines are the members as this machine sees them (listMachines); in the daemon's first two presence intervals
// (justStarted), the ones it has not heard yet as the previous daemon last wrote them.
func (d *daemonState) machines() []listed {
	seen := d.node.Table.All()
	d.mu.Lock()
	roots := cluster.Roots(d.paths)
	members := d.members
	d.mu.Unlock()
	var before map[string]listed
	if d.justStarted() {
		before = d.before
	}
	return listMachines(seen, members, before, d.me, roots)
}

// justStarted tells whether the daemon has run for less than two presence intervals: the machines it has not heard
// yet may only be the ones its own restart has not heard again.
func (d *daemonState) justStarted() bool { return clock.Now().Sub(d.born) < 2*cluster.Every }

// listMachines are the members as this machine (me) sees them: each one heard with its last presence and the
// repositories without workspace trust there (roots: the known paths), and the ones on the members list never
// heard, gone, unless before has them not gone (the previous daemon's, in the first presence intervals): those
// as it wrote them, their status, since and presence, their sessions included. Sorted by machine, the scheduler's
// machine marked: the lowest peer ID among those on or paused, as cluster.SchedulerOf picks it.
func listMachines(seen []cluster.Seen, members []cluster.Member, before map[string]listed, me string, roots map[string]string) []listed {
	var out []listed
	for _, s := range seen {
		p := s.Presence
		l := listed{Machine: s.Machine, Peer: s.Peer, Status: s.Status, Since: s.Since.Unix(), Here: s.Peer == me,
			Presence: &p, NoTrust: noTrustOf(p, roots)}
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
	for _, m := range members {
		if slices.ContainsFunc(out, func(l listed) bool { return l.Peer == m.Peer }) {
			continue
		}
		l := listed{Machine: m.Machine, Peer: m.Peer, Status: cluster.Away}
		if b, ok := before[m.Peer]; ok && b.Status != cluster.Away {
			l = b
			l.Here = m.Peer == me
		}
		out = append(out, l)
	}
	sched := ""
	for _, l := range out {
		if (l.Status == cluster.On || l.Status == cluster.Paused) && (sched == "" || l.Peer < sched) {
			sched = l.Peer
		}
	}
	for i := range out {
		out[i].Scheduler = out[i].Peer == sched
	}
	slices.SortFunc(out, func(a, b listed) int { return strings.Compare(a.Machine, b.Machine) })
	return out
}

// readBefore are the machines as the previous daemon last wrote them in cluster.json, by peer ID: read at the
// start, before this daemon writes it.
func readBefore() map[string]listed {
	var doc struct {
		Members []listed `json:"members"`
	}
	if b, err := os.ReadFile(clusterFile("cluster.json")); err == nil {
		_ = json.Unmarshal(b, &doc) // an unreadable file keeps none
	}
	out := map[string]listed{}
	for _, m := range doc.Members {
		if m.Peer != "" {
			out[m.Peer] = m
		}
	}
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
	d.mu.Lock()
	paths := maps.Clone(d.paths)
	d.mu.Unlock()
	doc := map[string]any{"updated": clock.Unix(), "here": d.name, "scheduler": sched, "members": ms, "repos": paths}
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
// repository's cycle here, the takes whose start never finished here, the starts waiting (handed to the scheduler
// beside it), and the scheduler when this machine runs it, once it has heard the others. A signal stops it at the next step (cycleSteps).
func (d *daemonState) cycles() error {
	path := self()
	alive := func() { _ = fsx.Write(clusterFile("daemon.alive"), strconv.FormatInt(clock.Unix(), 10)+"\n") } // the next cycle writes it again
	for {
		alive()
		// A newer binary at its own path (an update installed it): the service starts it again.
		if disk := proc.Run("", path, "version").Out(); disk != "" && state.Newer(disk, Version) {
			d.say("now on team " + disk + ": the service starts it")
			return nil
		}
		if !cycleSteps(d.ctx, d.refreshMembers, d.refreshAccounts, d.checkPaths, d.checkTrust, d.repoCycles, d.unfinishedStarts, alive,
			func() { d.handStarts(d.sendStarts) }, d.scheduleHere) {
			return nil
		}
		if clock.Sleep(d.ctx, envSeconds("DAEMON_CYCLE", 60)) != nil {
			return nil
		}
	}
}

// cycleSteps runs the steps of a cycle in their order until the daemon is told to stop (ctx ends): the step under
// way runs to its end, and no other starts. False when it stopped them.
func cycleSteps(ctx context.Context, steps ...func()) bool {
	for _, step := range steps {
		if ctx.Err() != nil {
			return false
		}
		step()
	}
	return ctx.Err() == nil
}

// scheduleHere runs the scheduler when this machine runs it, once it has heard the others.
func (d *daemonState) scheduleHere() {
	if s, ok := cluster.SchedulerOf(d.node.Table.All()); ok && s.Peer == d.me && d.heardOthers() {
		d.schedule()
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
// and on its account, once the reading a nudge asked for ends (oneAtATime), and keeps writing the files the board
// reads of it (dispatcher.alive, dispatcher.version). While this machine starts nothing (no good accounts file
// known) it runs none: a cycle starts sessions, and their account is unknown. Told to stop, it starts no other
// repository's: the one under way runs to its end, no signal passed to it.
func (d *daemonState) repoCycles() {
	d.mu.Lock()
	repos := localRepos(d.roots, d.accts)
	blocked := d.blocked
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
	if blocked != "" {
		return
	}
	names := make([]string, 0, len(repos))
	for full := range repos {
		names = append(names, full)
	}
	slices.Sort(names)
	for _, full := range names {
		if d.ctx.Err() != nil {
			return // told to stop: the repository under way ended its cycle, the next ones run none
		}
		r := repos[full]
		dir := state.RepoDir(state.Key(full))
		_ = os.MkdirAll(dir, 0o755) // the writes below tell
		mark := func() {
			_ = fsx.Write(filepath.Join(dir, "dispatcher.alive"), strconv.FormatInt(clock.Unix(), 10)+"\n") // written again at the next cycle
			_ = fsx.Write(filepath.Join(dir, "dispatcher.version"), Version+"\n")                           // written again at the next cycle
		}
		mark()
		d.runsOf(full).run(func() { d.dispatchOf(r) })
		mark()
	}
}

// dispatchOf runs team dispatch with those arguments for a repository here, in its main checkout and on its
// account, what it prints going to the daemon's log.
func (d *daemonState) dispatchOf(r *localRepo, args ...string) {
	out := &lineLog{d: d, prefix: r.full + ": "}
	args = append([]string{"dispatch"}, args...)
	if res := (proc.Cmd{Dir: r.root, Env: envOf(r.config), Stdout: out, Stderr: out}).Run(self(), args...); !res.OK() {
		d.say(r.full + ": team " + strings.Join(args, " ") + " exited " + strconv.Itoa(res.Code))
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

// openSocket opens the socket the team commands reach the daemon on (mode 0600): one JSON request and one JSON
// answer per connection, once serveOn takes them. Until then a command's connection waits, its answer with it.
func openSocket() (net.Listener, error) {
	path := clusterFile("daemon.sock")
	_ = os.Remove(path) // a socket left by a daemon that died; the lock says none runs
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(err, l.Close())
	}
	return l, nil
}

// serveOn answers the commands on the socket, a signal to stop included, until the socket closes as the process
// ends.
func (d *daemonState) serveOn(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go d.serve(c)
	}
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
	case "nudge":
		ans = d.nudge(req)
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
		text = d.name + " is paused: it gets no new issue from the scheduler (team start-dev --on still starts one there), its sessions finish their work"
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

// onControl answers a request of another machine on /team/control/1: a pause, a resume, or a start the user
// asked for on that machine, for the scheduler.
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
