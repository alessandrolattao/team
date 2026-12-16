package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/accounts"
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
	full       string
	root       string   // its main checkout here
	config     string   // the account its sessions start on here (accounts.Choose), as CLAUDE_CONFIG_DIR: "" the default
	techConfig string   // the account of its tech lead here, as CLAUDE_CONFIG_DIR
	techLead   bool     // a tech lead of it is registered here
	sessions   []string // its sessions not done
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

// localRepos are the repositories with a session here not done, by <owner>/<name>: the checkout of its tech lead
// when one is registered here (a live one first), else of any of its sessions; and the account its sessions start
// on, as the accounts file (m) and its tech lead here choose it.
func localRepos(roots map[string]string, m accounts.Map) map[string]*localRepo {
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
				r.root, r.techConfig, r.techLead = root, s.config, true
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
			continue
		}
		r.config = accounts.Choose(m, full, r.techConfig, r.techLead)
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
	res := proc.Cmd{Env: envOf(config)}.Claude("agents", "--json", "--all")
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

// accountState is how an account stands on this machine: its CLAUDE_CONFIG_DIR ("" the default one), its name
// (its folder with ~), whether its folder is missing, whether it is ready (and why not), and its plan usage as
// clessidra --json gives it.
type accountState struct {
	config  string
	name    string
	missing bool
	status  accounts.Status
	usage   string
}

// loggedIn tells whether claude auth status says the account is logged in.
func loggedIn(config string) bool {
	res := proc.Cmd{Env: envOf(config)}.Claude("auth", "status", "--json")
	var st struct {
		LoggedIn bool `json:"loggedIn"`
	}
	return res.OK() && json.Unmarshal([]byte(res.Stdout), &st) == nil && st.LoggedIn
}

// readAccount is how an account stands now: its folder, claude auth status on it, and its 5-hour window.
func readAccount(config string) accountState {
	st := accountState{config: config, name: accounts.Name(config)}
	exists := fsx.IsDir(accounts.Folder(config))
	in := false
	if exists {
		in = loggedIn(config)
		st.usage = usageOf(config)
	}
	h5 := windowOf(st.usage, "5h")
	st.missing = !exists
	st.status = accounts.Check(exists, in, h5.RunOut(), usageAt(h5.ResetsAt, "5h"))
	return st
}

// accountsOf are the accounts of this machine as its presence carries them: the hash of each one's id, never its
// email, its folder with ~, whether it is ready, the owners the accounts file (m) lists for it, and its plan usage.
// One whose folder is missing is carried only when the file lists it: not ready.
func accountsOf(states []accountState, m accounts.Map) []cluster.Account {
	var out []cluster.Account
	for _, st := range states {
		owners := m.Owners(st.name)
		if st.missing && len(owners) == 0 {
			continue
		}
		a := cluster.Account{Default: st.config == "", Folder: st.name, Ready: st.status.Ready, Missing: st.missing,
			Owners: owners, H5: windowOf(st.usage, "5h"), D7: windowOf(st.usage, "7d")}
		if !st.missing {
			a.Hash = cluster.AccountHash(st.config)
		}
		out = append(out, a)
	}
	return out
}

// liveIn tells whether the session is live as the daemon counts it, with that agent list: its heartbeat, or
// a process behind it.
func liveIn(id string, list []*ojson.Object) bool {
	return state.Alive(id) || repo.RunningIn(list, id)
}

// claudeJSON is the .claude.json of an account (config: its CLAUDE_CONFIG_DIR, "" the default one), where Claude
// Code keeps the workspace trust: in its folder, or in the home for the default one.
func claudeJSON(config string) string {
	if config == "" {
		return filepath.Join(os.Getenv("HOME"), ".claude.json")
	}
	return filepath.Join(accounts.Folder(config), ".claude.json")
}

// trustsIn tells whether a .claude.json's text gives the workspace trust on that main checkout (root, its absolute
// path): projects["<root>"].hasTrustDialogAccepted is true.
func trustsIn(text []byte, root string) bool {
	var doc struct {
		Projects map[string]json.RawMessage `json:"projects"`
	}
	if json.Unmarshal(text, &doc) != nil {
		return false
	}
	var project struct {
		Trusted bool `json:"hasTrustDialogAccepted"`
	}
	raw, ok := doc.Projects[root]
	return ok && json.Unmarshal(raw, &project) == nil && project.Trusted
}

// untrustedOf are the repositories this machine knows the path of (repos: those with a session here; known: the
// known paths, by <owner>/<name>) without workspace trust here, each with why: their main checkout here
// (cluster.CheckoutRoot) is not there, or the account their developers start on here (the one runAssignment
// picks: their sessions' here, else the one the accounts file m gives) does not trust it. read is a file's text,
// nil when it cannot be read.
func untrustedOf(repos map[string]*localRepo, known map[string]string, m accounts.Map, read func(file string) []byte) map[string]string {
	names := map[string]bool{}
	for full := range repos {
		names[full] = true
	}
	for full := range known {
		names[full] = true
	}
	texts := map[string][]byte{}
	out := map[string]string{}
	for full := range names {
		own, techLead, config := "", false, accounts.Choose(m, full, "", false)
		if r := repos[full]; r != nil {
			own, techLead, config = r.root, r.techLead, r.config
		}
		root := cluster.CheckoutRoot(own, techLead, cluster.RootOf(known, full))
		file := claudeJSON(config)
		if _, ok := texts[file]; !ok {
			texts[file] = read(file)
		}
		switch {
		case !hasCheckout(root):
			out[full] = "no checkout of it at " + root
		case !trustsIn(texts[file], root):
			out[full] = "no workspace trust on " + root + " for the account " + accounts.Name(config)
		}
	}
	return out
}

// presenceOf is the presence of this machine: its name, version, state and load (its GPU's too, when it has one
// that can be read), its accounts (as accountsOf carries them), for each repository with a session here its
// sessions not done (a stuck one with its detail, a dead one marked: no heartbeat, no process in its account's
// agent list), their addresses, its checkout and that checkout's path, the repositories whose path it cannot
// host, and those without workspace trust here (untrustedOf) among the others: a path it cannot host is no
// checkout, so nothing to trust until it is one. agents are the agent lists by account.
func presenceOf(name string, repos map[string]*localRepo, agents map[string][]*ojson.Object, accts []cluster.Account, cannotHost, untrusted []string) cluster.Presence {
	cpu, ram := cluster.Load()
	p := cluster.Presence{Machine: name, Version: Version, State: cluster.On, CPU: cpu, RAM: ram, Accounts: accts,
		Repos: []cluster.RepoLoad{}, CannotHost: cannotHost}
	p.GPU, p.VRAM = cluster.GPU()
	for _, full := range untrusted {
		if p.CanHost(full) {
			p.Untrusted = append(p.Untrusted, full)
		}
	}
	if fsx.IsFile(clusterFile("paused")) {
		p.State = cluster.Paused
	}
	names := make([]string, 0, len(repos))
	for full := range repos {
		names = append(names, full)
	}
	slices.Sort(names)
	for _, full := range names {
		r := repos[full]
		load := cluster.RepoLoad{Repo: full, TechLead: r.techLead, Sessions: []cluster.Session{}, Root: r.root}
		if r.techLead {
			load.Account = cluster.AccountHash(r.techConfig)
		}
		for _, id := range r.sessions {
			// Where the nudges for the comments written to it go, live or not: a dead one reads them once resumed.
			switch a := repo.AddressOf(id); {
			case a == "tech lead", strings.HasPrefix(a, "dev #"), strings.HasPrefix(a, "review #"), strings.HasPrefix(a, "qa #"):
				if !slices.Contains(load.Addresses, a) {
					load.Addresses = append(load.Addresses, a)
				}
			}
			// Listed live or not: one whose session stopped or ended still holds its issue. Dead, it is no load of
			// this machine (cluster.Presence.Live).
			st := state.Status(id)
			s := cluster.Session{Role: st.String("role"), State: st.String("state"), Stage: st.String("stage"),
				Dead: !liveIn(id, agents[fsx.Read(state.File(id, "config"))])}
			if s.State == "stuck" {
				s.Detail = st.String("detail")
			}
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
