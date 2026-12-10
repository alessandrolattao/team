package cli

import (
	"context"
	"encoding/json"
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

// refreshAccounts reads the accounts file again (one that is not valid is not used: the last good one stays, and
// the log says why once), how each account stands here (the default one, the file's, its tech leads' here), and
// hands the memory sync the default account and the file's whose folder is here.
func (d *daemonState) refreshAccounts() {
	m, err := accounts.Read()
	d.mu.Lock()
	switch {
	case err != nil:
		if why := err.Error(); why != d.acctErr {
			d.acctErr = why
			d.say(accounts.File() + " is not used, the last good one stays: " + why)
		}
		m = d.accts
	default:
		if d.acctErr != "" {
			d.acctErr = ""
			d.say(accounts.File() + " is used again")
		}
		d.accts = m
	}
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

// accountState is how the account stands here, as the last cycle read it; read now when it did not.
func (d *daemonState) accountState(config string) accountState {
	d.mu.Lock()
	for _, st := range d.states {
		if st.config == config {
			d.mu.Unlock()
			return st
		}
	}
	d.mu.Unlock()
	return readAccount(config)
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
