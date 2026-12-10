package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/state"
)

// What this machine works on, read from the sessions' folders: the repositories, their checkouts and accounts,
// and the presence the daemon announces.

// localRepo is a repository with a session on this machine that is not done.
type localRepo struct {
	full     string
	root     string   // its main checkout here
	config   string   // the account its developers start on here: its tech lead's (CLAUDE_CONFIG_DIR), "" the default
	techLead bool     // a tech lead of it is registered here
	sessions []string // its sessions not done
}

// localSession is one session's folder as the daemon reads it.
type localSession struct {
	id     string
	status *ojson.Object
	cwd    string
	config string
}

// localSessions are the sessions of this machine that are not done, with a repository.
func localSessions() []localSession {
	var out []localSession
	for _, f := range fsx.Glob(filepath.Join(state.SessionsDir(), "*", "status")) {
		id := filepath.Base(filepath.Dir(f))
		st, ok := state.ReadStatus(id)
		if !ok || st.String("state") == "done" || st.String("repo") == "" || st.String("role") == "" {
			continue
		}
		out = append(out, localSession{id: id, status: st, cwd: fsx.Read(state.File(id, "cwd")), config: fsx.Read(state.File(id, "config"))})
	}
	return out
}

// rootOf is the main checkout of the repository a folder is in (its main checkout or a worktree), "" when it is
// none; roots remembers the answers.
func rootOf(dir string, roots map[string]string) string {
	if r, ok := roots[dir]; ok {
		return r
	}
	root := ""
	if fsx.IsDir(dir) {
		if res := proc.Run(dir, "git", "rev-parse", "--git-common-dir"); res.OK() {
			c := res.Out()
			if !filepath.IsAbs(c) {
				c = filepath.Join(dir, c)
			}
			root = filepath.Clean(filepath.Join(c, ".."))
		}
	}
	if roots != nil && root != "" {
		roots[dir] = root
	}
	return root
}

// localRepos are the repositories with a session here not done, by <owner>/<name>: the checkout and account of
// its tech lead when one is registered here (a live one first), else of any of its sessions and the default
// account.
func localRepos(roots map[string]string) map[string]*localRepo {
	out := map[string]*localRepo{}
	for _, s := range localSessions() {
		full := s.status.String("repo")
		r := out[full]
		if r == nil {
			r = &localRepo{full: full}
			out[full] = r
		}
		r.sessions = append(r.sessions, s.id)
		if s.status.String("role") == "tech-lead" {
			if root := rootOf(s.cwd, roots); root != "" && (!r.techLead || state.Alive(s.id)) {
				r.root, r.config, r.techLead = root, s.config, true
			}
			continue
		}
		if r.root == "" {
			r.root = rootOf(s.cwd, roots)
		}
	}
	for full, r := range out {
		if r.root == "" {
			delete(out, full)
		}
	}
	return out
}

// envOf is this process's environment, its Claude Code variables out, on that account ("" the default one).
func envOf(config string) []string {
	env := proc.Without(os.Environ())
	if config != "" {
		env = proc.Set(env, "CLAUDE_CONFIG_DIR", config)
	}
	return env
}

// agentsOf is the whole agent list of an account (claude agents --json --all), nil when it cannot be read.
func agentsOf(config string) []*ojson.Object {
	res := proc.Cmd{Env: envOf(config)}.Run("claude", "agents", "--json", "--all")
	if !res.OK() {
		return nil
	}
	list, _ := repo.Agents(res.Stdout)
	return list
}

// usageOf is the plan usage of an account ("" the default one) as clessidra --json gives it, read at most every
// 5 minutes (the usage API rate-limits frequent readers); when a read fails, the last good one holds for 30
// minutes.
func usageOf(config string) string {
	home := config
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".claude")
	}
	dir := filepath.Join(state.TeamState(), "usage")
	file := filepath.Join(dir, strings.ReplaceAll(home, "/", "_")+".json")
	_ = os.MkdirAll(dir, 0o755) // the reads below then find nothing
	if fsx.NewerThan(file, 5) {
		return fsx.Read(file)
	}
	if res := (proc.Cmd{Env: envOf(config)}).Run("clessidra", "--json"); res.OK() {
		fresh := res.Out()
		if v, err := ojson.ParseValue([]byte(fresh)); err == nil {
			if o, ok := v.(*ojson.Object); ok && o.Truthy("windows") {
				_ = fsx.WriteAtomic(file, file+"."+strconv.Itoa(os.Getpid()), fresh+"\n") // read again next time
				return fresh
			}
		}
	}
	if fsx.NewerThan(file, 30) {
		return fsx.Read(file)
	}
	return ""
}

// windowOf is a window of clessidra --json as the presence carries it.
func windowOf(usage, window string) cluster.Window {
	row := usageRow(usage, window)
	if row == nil {
		return cluster.Window{}
	}
	used, _ := strconv.Atoi(row[1])
	w := cluster.Window{Outcome: row[0], Used: used}
	if row[2] != "-" {
		w.ResetsAt = row[2]
	}
	return w
}

// accountOf is an account as the presence carries it: the hash of its id, never its email, and its plan usage.
func accountOf(config string) cluster.Account {
	use := usageOf(config)
	return cluster.Account{Hash: cluster.AccountHash(config), Default: config == "", H5: windowOf(use, "5h"), D7: windowOf(use, "7d")}
}

// liveIn tells whether the session is live as the daemon counts it, with that agent list: its heartbeat, or
// a process behind it.
func liveIn(id string, list []*ojson.Object) bool {
	return state.Alive(id) || repo.RunningIn(list, id)
}

// presenceOf is the presence of this machine: its name, version, state and load, its accounts, and for each
// repository with a session here its live sessions, the addresses of its sessions not done and its checkout. agents are the agent lists by account.
func presenceOf(name string, repos map[string]*localRepo, agents map[string][]*ojson.Object) cluster.Presence {
	cpu, ram := cluster.Load()
	p := cluster.Presence{Machine: name, Version: Version, State: cluster.On, CPU: cpu, RAM: ram, Repos: []cluster.RepoLoad{}}
	if fsx.IsFile(clusterFile("paused")) {
		p.State = cluster.Paused
	}
	configs := []string{""}
	for _, r := range repos {
		if r.techLead && !slices.Contains(configs, r.config) {
			configs = append(configs, r.config)
		}
	}
	slices.Sort(configs)
	for _, c := range configs {
		p.Accounts = append(p.Accounts, accountOf(c))
	}
	names := make([]string, 0, len(repos))
	for full := range repos {
		names = append(names, full)
	}
	slices.Sort(names)
	for _, full := range names {
		r := repos[full]
		load := cluster.RepoLoad{Repo: full, TechLead: r.techLead, Sessions: []cluster.Session{}}
		if r.techLead {
			load.Account = cluster.AccountHash(r.config)
		}
		for _, id := range r.sessions {
			// Where the nudges for the comments written to it go, live or not: a dead one reads them once resumed.
			switch a := repo.AddressOf(id); {
			case a == "tech lead", strings.HasPrefix(a, "dev #"), strings.HasPrefix(a, "review #"), strings.HasPrefix(a, "qa #"):
				if !slices.Contains(load.Addresses, a) {
					load.Addresses = append(load.Addresses, a)
				}
			}
			if !liveIn(id, agents[fsx.Read(state.File(id, "config"))]) {
				continue
			}
			st := state.Status(id)
			s := cluster.Session{Role: st.String("role"), State: st.String("state"), Stage: st.String("stage")}
			if since, ok := fsx.Digits(st.String("since")); ok {
				s.Since = since
			}
			if st.Get("issue") != nil {
				s.Issue = repo.ToString(st.Get("issue"))
			}
			load.Sessions = append(load.Sessions, s)
		}
		slices.Sort(load.Addresses)
		dir := state.RepoDir(state.Key(full))
		if holder := fsx.Line(filepath.Join(dir, "checkout"), 1); holder != "" {
			load.Checkout.Holder = repo.AddressOf(holder)
		}
		for _, w := range fsx.Lines(filepath.Join(dir, "checkout.queue")) {
			if w = strings.TrimSpace(w); w != "" {
				load.Checkout.Queue = append(load.Checkout.Queue, repo.AddressOf(w))
			}
		}
		p.Repos = append(p.Repos, load)
	}
	return p
}
