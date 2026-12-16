package cluster

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
)

// PresenceTopic is the gossipsub topic of the presences, signed and verified (gossipsub's default).
const PresenceTopic = "team/1/presence"

// Every is how often a machine announces its presence; Gone is how long a machine may go without one before it
// is gone.
const (
	Every = 10 * time.Second
	Gone  = 30 * time.Second
)

// The states of a machine.
const (
	On     = "on"
	Paused = "paused"
	Away   = "gone"
)

// Presence is what a machine announces every 10 seconds: who it is, its state and load (its GPU's too, when it
// has one that can be read), its Claude accounts, for each repository it works on its sessions not done and its
// checkout, the repositories whose path it cannot host, and those without workspace trust there. A reader ignores
// what it does not know: the message only ever grows.
type Presence struct {
	Machine    string     `json:"machine"`
	Peer       string     `json:"peer"`
	Version    string     `json:"version"`
	State      string     `json:"state"`          // on or paused
	CPU        float64    `json:"cpu"`            // %
	RAM        float64    `json:"ram"`            // %
	GPU        *float64   `json:"gpu,omitempty"`  // %, its GPU's use (GPU); absent when it has none that can be read
	VRAM       *float64   `json:"vram,omitempty"` // %, its GPU's video memory in use; absent as GPU is, and for an Intel GPU
	Accounts   []Account  `json:"accounts"`
	Repos      []RepoLoad `json:"repos"`
	CannotHost []string   `json:"cannot_host,omitempty"` // <owner>/<name>: the repositories whose path it cannot host
	Untrusted  []string   `json:"untrusted,omitempty"`   // <owner>/<name>: the repositories without workspace trust there (Trusts)
}

// Account is one Claude account of a machine: the sha256 of its account id, never its email, whether it is the
// machine's default account (~/.claude), its folder with ~ for the home (the name the machines know it by),
// whether it is ready there (its folder there, logged in, its 5-hour window not run out), whether its folder is
// missing there (an account of the machine's accounts file only), the owners that file lists for it, and its plan
// usage as clessidra reads it. A machine of an older version names no folder.
type Account struct {
	Hash    string   `json:"hash"`
	Default bool     `json:"default,omitempty"`
	Folder  string   `json:"folder,omitempty"`
	Ready   bool     `json:"ready,omitempty"`
	Missing bool     `json:"missing,omitempty"`
	Owners  []string `json:"owners,omitempty"`
	H5      Window   `json:"h5"`
	D7      Window   `json:"d7"`
}

// IsReady tells whether a developer can start on the account: ready, as its machine says; for a machine of an
// older version, which says nothing of it, its 5-hour window not run out.
func (a Account) IsReady() bool {
	if a.Folder == "" {
		return !a.H5.RunOut()
	}
	return a.Ready
}

// Window is one window of the plan usage: clessidra's outcome (lasts, runs_out, limit_reached, too_early,
// not_started, no_data; "" when unread) and the whole percentage used.
type Window struct {
	Outcome  string `json:"outcome"`
	Used     int    `json:"used"`
	ResetsAt string `json:"resets_at,omitempty"`
}

// RunOut tells whether the window has run out: its limit reached until it resets.
func (w Window) RunOut() bool { return w.Outcome == "limit_reached" }

// RepoLoad is one repository on a machine: whether a tech lead is registered there and on which account (the
// one its developers start on there when the accounts file does not list its owner), its sessions not done, live
// or not, the addresses of those sessions (where the nudges for the comments written to them go: "tech lead",
// "dev #42"), its main checkout, and the path of that checkout (absolute).
type RepoLoad struct {
	Repo      string    `json:"repo"`
	TechLead  bool      `json:"tech_lead,omitempty"`
	Account   string    `json:"account,omitempty"`
	Sessions  []Session `json:"sessions"`
	Addresses []string  `json:"addresses,omitempty"`
	Checkout  Checkout  `json:"checkout"`
	Root      string    `json:"root,omitempty"`
}

// Session is one session not done of a repository on a machine: its role, issue, state and stage, since when it
// is in its state (epoch seconds, 0 when unknown), and, when it is stuck, why ("session ended"), as the boards of
// the other machines show it; and whether it is dead: no heartbeat and no process behind it, as when its session
// stopped or ended. A machine of an older version announces its live sessions only, none of them dead.
type Session struct {
	Role   string `json:"role"`
	Issue  string `json:"issue,omitempty"`
	State  string `json:"state"`
	Stage  string `json:"stage,omitempty"`
	Since  int64  `json:"since,omitempty"`
	Detail string `json:"detail,omitempty"`
	Dead   bool   `json:"dead,omitempty"`
}

// Checkout is a repository's main checkout on a machine: who holds it and who waits for it, as their addresses
// ("dev #42").
type Checkout struct {
	Holder string   `json:"holder,omitempty"`
	Queue  []string `json:"queue,omitempty"`
}

// Live are the machine's live sessions that build and test, every repository's: its developers, reviewers and QA
// agents (roles dev, review and qa); its tech leads and spikes do not count, nor does a dead one, which uses
// nothing of the machine.
func (p Presence) Live() int {
	n := 0
	for _, r := range p.Repos {
		for _, s := range r.Sessions {
			if s.Dead {
				continue
			}
			switch s.Role {
			case "dev", "review", "qa":
				n++
			}
		}
	}
	return n
}

// Developing tells whether a developer of that issue lives on the machine: a dead one does not, so an issue
// released from it (a takeover, team claim release) is placed again, as when its machine is gone.
func (p Presence) Developing(repo, issue string) bool {
	for _, r := range p.Repos {
		if !strings.EqualFold(r.Repo, repo) {
			continue
		}
		for _, s := range r.Sessions {
			if s.Role == "dev" && s.Issue == issue && !s.Dead {
				return true
			}
		}
	}
	return false
}

// AccountFor is the account a developer of that repository (<owner>/<name>) starts on there, as that machine
// chooses it: the one its own accounts file lists for the owner; else its tech lead's when one is registered
// there; else the machine's default; nil when it is not known.
func (p Presence) AccountFor(repo string) *Account {
	owner, _, _ := strings.Cut(repo, "/")
	for i, a := range p.Accounts {
		if slices.ContainsFunc(a.Owners, func(o string) bool { return strings.EqualFold(o, owner) }) {
			return &p.Accounts[i]
		}
	}
	hash := ""
	for _, r := range p.Repos {
		if strings.EqualFold(r.Repo, repo) && r.TechLead {
			hash = r.Account
		}
	}
	for i, a := range p.Accounts {
		if (hash != "" && a.Hash == hash) || (hash == "" && a.Default) {
			return &p.Accounts[i]
		}
	}
	return nil
}

// Has tells whether the machine works on that repository: a session of it there, so its main checkout.
func (p Presence) Has(repo string) bool {
	return slices.ContainsFunc(p.Repos, func(r RepoLoad) bool { return strings.EqualFold(r.Repo, repo) })
}

// CanHost tells whether the machine can host that repository at its known path: it does not list it among those
// it cannot.
func (p Presence) CanHost(repo string) bool {
	return !slices.ContainsFunc(p.CannotHost, func(r string) bool { return strings.EqualFold(r, repo) })
}

// Trusts tells whether the account a developer of that repository starts on there trusts the repository's main
// checkout there: the machine does not list it among those without workspace trust (one with no checkout there
// among them).
func (p Presence) Trusts(repo string) bool {
	return !slices.ContainsFunc(p.Untrusted, func(r string) bool { return strings.EqualFold(r, repo) })
}

// RootThere is the main checkout that machine starts a developer of that repository in, as CheckoutRoot gives it
// from its presence and the known paths (roots: <owner>/<name> -> its main checkout's path); "" when none.
func (p Presence) RootThere(repo string, roots map[string]string) string {
	own, techLead := "", false
	for _, r := range p.Repos {
		if strings.EqualFold(r.Repo, repo) {
			own, techLead = r.Root, r.TechLead
		}
	}
	return CheckoutRoot(own, techLead, RootOf(roots, repo))
}

// Seen is a machine of the cluster as this one sees it: its last presence, when it came, and since when it
// is in its state.
type Seen struct {
	Presence
	Status string    // on, paused or gone
	Since  time.Time // since when it is in that status
	At     time.Time // when its last presence came; zero when none ever did
}

// HasDeveloper tells whether a developer of that issue lives on the machine and the machine is not gone. A gone
// machine's last presence says nothing of an issue released since (a takeover, team claim release): GitHub keeps
// its other issues In progress, out of the queue.
func (s Seen) HasDeveloper(repo, issue string) bool {
	return s.Status != Away && s.Developing(repo, issue)
}

// Table is what this machine knows of the others: their last presence and whether they are gone. A machine is
// gone after Gone without a presence, or at once when its connection drops; a presence brings it back.
type Table struct {
	mu   sync.Mutex
	seen map[string]*Seen // by peer ID
}

// NewTable is an empty table.
func NewTable() *Table { return &Table{seen: map[string]*Seen{}} }

// Heard records a presence, received now.
func (t *Table) Heard(p Presence) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.heard(p)
}

// HeardIf records a presence, received now, when live says so, asked under the table's lock: a drop (Dropped)
// waits for it, so one that comes after live answered is recorded after the presence, never lost under it.
func (t *Table) HeardIf(p Presence, live func() bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if live() {
		t.heard(p)
	}
}

// heard records a presence, received now, the table's lock held.
func (t *Table) heard(p Presence) {
	now := clock.Now()
	s := t.seen[p.Peer]
	if s == nil {
		s = &Seen{}
		t.seen[p.Peer] = s
	}
	status := p.State
	if status != Paused {
		status = On
	}
	if s.Status != status || s.Since.IsZero() {
		s.Since = now
	}
	s.Presence, s.Status, s.At = p, status, now
}

// Dropped records that the connection to that peer dropped: it is gone now.
func (t *Table) Dropped(peerID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.seen[peerID]; s != nil && s.Status != Away {
		s.Status, s.Since = Away, clock.Now()
	}
}

// Forget takes out the machines no longer on the members list.
func (t *Table) Forget(keep func(peerID string) bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.seen {
		if !keep(id) {
			delete(t.seen, id)
		}
	}
}

// expire marks gone, as of now, the machines whose last presence is older than Gone.
func (t *Table) expire(now time.Time) {
	for _, s := range t.seen {
		if s.Status != Away && now.Sub(s.At) > Gone {
			s.Status, s.Since = Away, s.At.Add(Gone)
		}
	}
}

// All are the machines known, gone ones included, by peer ID.
func (t *Table) All() []Seen {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expire(clock.Now())
	out := make([]Seen, 0, len(t.seen))
	for _, s := range t.seen {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b Seen) int { return strings.Compare(a.Peer, b.Peer) })
	return out
}
