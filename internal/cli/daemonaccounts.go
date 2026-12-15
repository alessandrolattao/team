package cli

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/alessandrolattao/team/internal/accounts"
	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/memsync"
)

// What the daemon keeps of the accounts, the paths and the memory: at each cycle it reads the accounts file again
// and how each account stands here, checks which repositories' paths this machine can host, and hands the memory
// sync the accounts it covers.

// goodAccounts is the accounts file the daemon goes by: the last valid one it read, kept on disk (path) so that
// it survives a restart; known is false while no valid one was ever read on this machine.
type goodAccounts struct {
	path  string
	m     accounts.Map
	known bool
}

// goodAccountsFile is where the daemon keeps the last good accounts file.
func goodAccountsFile() string { return clusterFile("accounts.good.json") }

// accountsAsDaemon is the accounts file as the daemon goes by it: the file when it is valid, none listed when there
// is none, else the last good one the daemon kept (none listed when it kept none).
func accountsAsDaemon() accounts.Map {
	m, _, err := accounts.Load()
	if err != nil {
		return loadGoodAccounts(goodAccountsFile()).m
	}
	return m
}

// loadGoodAccounts is the last good accounts file kept at path: not known when there is none there, or it is not
// valid.
func loadGoodAccounts(path string) goodAccounts {
	g := goodAccounts{path: path, m: accounts.Map{}}
	if b, err := os.ReadFile(path); err == nil {
		if m, err := accounts.Parse(b); err == nil {
			g.m, g.known = m, true
		}
	}
	return g
}

// take takes the accounts file as accounts.Load gave it (there whether it is there, readErr its error): a valid
// one that is there is the good one from then on, written to disk when it changed; a missing one lists no owner
// but is no good one, and removes the one kept, so that a file written later that is not valid blocks the
// machine instead of falling back; one that is not valid leaves the good one as it was. The error is the write's
// or the removal's.
func (g *goodAccounts) take(m accounts.Map, there bool, readErr error) error {
	switch {
	case readErr != nil:
		return nil
	case !there:
		g.m, g.known = accounts.Map{}, false
		if err := os.Remove(g.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	case g.known && maps.Equal(g.m, m) && fsx.IsFile(g.path):
		return nil
	}
	g.m, g.known = m, true
	return cluster.WriteJSON(g.path, m)
}

// accountsRead is what the daemon makes of a read of the accounts file (file its path, there whether it is there,
// err why it is not valid), with a good one known or not, was why the read before was not used: why this one is
// not used ("" when it is), why the machine starts nothing ("" when it may), and the line to log, "" when nothing
// changed.
func accountsRead(file, machine string, there bool, err error, known bool, was string) (why, blocked, line string) {
	switch {
	case err == nil && was == "":
	case err == nil && !there:
		line = file + " is gone: no owner is listed"
	case err == nil:
		line = file + " is used again"
	case known:
		why = err.Error()
		if why != was {
			line = file + " is not used, the last good one stays: " + why
		}
	default:
		why = err.Error()
		blocked = file + " is not valid, and no good one is known here: " + why
		if why != was {
			line = machine + " starts nothing until it is valid: " + blocked
		}
	}
	return why, blocked, line
}

// notReadYet is why a daemon that knows no good accounts file starts nothing before its first read of the file.
const notReadYet = "the accounts file is not read yet"

// refreshAccounts reads the accounts file again: a valid one is the good one, kept on disk (a missing one lists no
// owner, and keeps none); one that is not valid is not used, the last good one stays, and the log says why once;
// with no good one known, the machine starts
// nothing until the file is valid, every account here not ready, and the log says why once. Then it reads how
// each account stands here (the default one, the file's, its tech leads' here), and hands the memory sync the
// default account and the file's whose folder is here.
func (d *daemonState) refreshAccounts() {
	m, there, err := accounts.Load()
	d.mu.Lock()
	if werr := d.good.take(m, there, err); werr != nil {
		d.say(d.good.path + " is not kept: " + werr.Error())
	}
	var blocked, line string
	d.acctErr, blocked, line = accountsRead(accounts.File(), d.name, there, err, d.good.known, d.acctErr)
	if line != "" {
		d.say(line)
	}
	if err != nil {
		m = d.good.m
	}
	d.accts, d.blocked = m, blocked
	repos := localRepos(d.roots, m)
	d.mu.Unlock()
	configs := append([]string{""}, m.Configs()...)
	for _, r := range repos {
		if r.techLead && !slices.Contains(configs, r.techConfig) {
			configs = append(configs, r.techConfig)
		}
	}
	slices.Sort(configs)
	configs = slices.Compact(configs)
	states := make([]accountState, 0, len(configs))
	synced := map[string]string{}
	for _, c := range configs {
		st := readAccount(c)
		if blocked != "" {
			st.status = accounts.Status{Why: blocked}
		}
		states = append(states, st)
		if !st.missing && (c == "" || slices.Contains(m.Configs(), c)) {
			synced[st.name] = accounts.Folder(c)
		}
	}
	d.mu.Lock()
	d.states = states
	d.mu.Unlock()
	d.mem.SetAccounts(d.ctx, synced)
}

// readPaths are the repositories' paths cluster.json kept, from the daemon's last run.
func readPaths() map[string]cluster.Kept {
	var doc struct {
		Repos map[string]cluster.Kept `json:"repos"`
	}
	if b, err := os.ReadFile(clusterFile("cluster.json")); err == nil {
		_ = json.Unmarshal(b, &doc) // an unreadable file keeps none
	}
	if doc.Repos == nil {
		return map[string]cluster.Kept{}
	}
	return doc.Repos
}

// checkPaths checks, for each repository whose path is known, whether this machine can host it there: a checkout
// there, or a path it can create. The presence lists those it cannot; the log says why once, when it changes.
func (d *daemonState) checkPaths() {
	d.mu.Lock()
	paths := maps.Clone(d.paths)
	was := maps.Clone(d.cannot)
	d.mu.Unlock()
	cannot := map[string]string{}
	for _, repo := range slices.Sorted(maps.Keys(paths)) {
		root := paths[repo].Root
		if ok, why := cluster.Hostable(root); !ok {
			cannot[repo] = why
			if was[repo] != why {
				d.say(repo + ": " + d.name + " cannot host it: " + why)
			}
		} else if was[repo] != "" {
			d.say(repo + ": hosted on " + d.name + " again, at " + root)
		}
	}
	d.mu.Lock()
	d.cannot = cannot
	d.mu.Unlock()
}

// checkTrust checks, for each repository this machine knows the path of, whether it has the workspace trust here
// (untrustedOf). The presence lists those it has not, which get no issue here; the log says why once, when it
// changes. While this machine starts nothing (no good accounts file known) no account is chosen: the trust is not
// read, and the last list stays.
func (d *daemonState) checkTrust() {
	d.mu.Lock()
	if d.blocked != "" {
		d.mu.Unlock()
		return
	}
	repos := localRepos(d.roots, d.accts)
	known := cluster.Roots(d.paths)
	m := d.accts
	was := maps.Clone(d.untrusted)
	d.mu.Unlock()
	untrusted := untrustedOf(repos, known, m, func(file string) []byte {
		b, _ := os.ReadFile(file) // one that cannot be read gives no trust
		return b
	})
	for _, repo := range slices.Sorted(maps.Keys(untrusted)) {
		if was[repo] != untrusted[repo] {
			d.say(repo + ": " + d.name + " gets none of its issues: " + untrusted[repo])
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(was)) {
		if _, ok := untrusted[repo]; !ok {
			d.say(repo + ": " + d.name + " has the workspace trust on it")
		}
	}
	d.mu.Lock()
	d.untrusted = untrusted
	d.mu.Unlock()
}

// memoryPeers are the machines on or paused, this one left out, with the accounts whose folder they have.
func (d *daemonState) memoryPeers() []memsync.Peer {
	var out []memsync.Peer
	for _, s := range d.node.Table.All() {
		if s.Peer == d.me || s.Status == cluster.Away {
			continue
		}
		p := memsync.Peer{ID: s.Peer, Machine: s.Machine}
		for _, a := range s.Accounts {
			if a.Folder != "" && !a.Missing {
				p.Accounts = append(p.Accounts, a.Folder)
			}
		}
		out = append(out, p)
	}
	return out
}

// askMemory sends a request of the memory sync to that machine and reads its answer.
func (d *daemonState) askMemory(ctx context.Context, to string, req memsync.Request) (memsync.Answer, error) {
	var ans memsync.Answer
	id, err := peer.Decode(to)
	if err != nil {
		return ans, err
	}
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = d.node.AskUpTo(c, id, cluster.MemoryProtocol, cluster.MaxMemoryMessage, req, &ans)
	return ans, err
}

// onMemory answers a request of another machine's memory sync.
func (d *daemonState) onMemory(ctx context.Context, from peer.ID, raw json.RawMessage) any {
	var req memsync.Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return memsync.Answer{Text: "unreadable request"}
	}
	return d.mem.Handle(ctx, from.String(), req)
}

// hasCheckout tells whether the folder is a checkout: its .git is there.
func hasCheckout(dir string) bool { return fsx.Exists(dir + "/.git") }
