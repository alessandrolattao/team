package memsync

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// KeepRemoved is how long a removed file stays in the index as a removal, so that a machine that still has it
// does not bring it back.
const KeepRemoved = 30 * 24 * time.Hour

// Store is what memory.json keeps: each account's files and when it last synced with each machine, and the
// machines' names.
type Store struct {
	Accounts map[string]*Account `json:"accounts"`
	Machines map[string]string   `json:"machines,omitempty"` // peer ID -> machine name
}

// Account is one account's part of the index, by its name (~ for the home): its files, by "<project>/<name>",
// and when it last synced with each machine (peer ID -> unix seconds).
type Account struct {
	Files  map[string]*Entry `json:"files"`
	Synced map[string]int64  `json:"synced,omitempty"`
}

// Entry is one file of the index: its sha256 ("" once removed), its modification time (of the removal for one
// removed), and the last hash agreed with each machine (peer ID -> hash, "" for a file both have not).
type Entry struct {
	Hash    string            `json:"hash,omitempty"`
	MTime   int64             `json:"mtime"`
	Removed bool              `json:"removed,omitempty"`
	Agreed  map[string]string `json:"agreed,omitempty"`
}

// AgreedWith is the last hash agreed with that machine, "" when none.
func (e *Entry) AgreedWith(peer string) string {
	if e == nil {
		return ""
	}
	return e.Agreed[peer]
}

// Agree records the hash agreed with that machine.
func (e *Entry) Agree(peer, hash string) {
	if e.Agreed == nil {
		e.Agreed = map[string]string{}
	}
	if hash == "" {
		delete(e.Agreed, peer)
		return
	}
	e.Agreed[peer] = hash
}

// Key is a file's key in its account: "<project>/<name>".
func Key(project, name string) string { return project + "/" + name }

// SplitKey is a key's project and name.
func SplitKey(key string) (project, name string) {
	project, name, _ = strings.Cut(key, "/")
	return project, name
}

// NewStore is an empty index.
func NewStore() *Store {
	return &Store{Accounts: map[string]*Account{}, Machines: map[string]string{}}
}

// LoadStore reads the index in that file, an empty one when there is none or it cannot be read.
func LoadStore(path string) *Store {
	s := NewStore()
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, s) != nil {
		return NewStore()
	}
	if s.Accounts == nil {
		s.Accounts = map[string]*Account{}
	}
	if s.Machines == nil {
		s.Machines = map[string]string{}
	}
	return s
}

// Account is that account's part of the index, made when missing.
func (s *Store) Account(name string) *Account {
	a := s.Accounts[name]
	if a == nil {
		a = &Account{Files: map[string]*Entry{}}
		s.Accounts[name] = a
	}
	if a.Files == nil {
		a.Files = map[string]*Entry{}
	}
	return a
}

// Expire takes out the removals older than KeepRemoved.
func (s *Store) Expire(now time.Time) {
	for _, a := range s.Accounts {
		for k, e := range a.Files {
			if e.Removed && now.Sub(time.Unix(0, e.MTime)) > KeepRemoved {
				delete(a.Files, k)
			}
		}
	}
}

// Remote is one file as another machine's index has it.
type Remote struct {
	Hash  string `json:"hash,omitempty"`
	MTime int64  `json:"mtime"`
}

// Summary is an account's files as the index exchange carries them, by key.
func (a *Account) Summary() map[string]Remote {
	out := make(map[string]Remote, len(a.Files))
	for k, e := range a.Files {
		out[k] = Remote{Hash: e.Hash, MTime: e.MTime}
	}
	return out
}

// Exchange is what an index exchange with a machine leads to, for one account they share: the files both have
// alike (removed or never written on both counting alike), whose hash this machine records as agreed with it; and
// the files this machine sends it: changed here since the last hash agreed with it, and not what it has. A file
// both changed is sent by both, and both resolve it alike.
func Exchange(mine *Account, theirs map[string]Remote, peer string) (agree map[string]string, send []string) {
	agree = map[string]string{}
	for k, e := range mine.Files {
		t := theirs[k]
		switch {
		case e.Hash == t.Hash:
			agree[k] = e.Hash
		case e.Hash != e.AgreedWith(peer):
			send = append(send, k)
		}
	}
	slices.Sort(send)
	return agree, send
}

// validPart tells whether a project folder's or a file's name is one the sync writes: one path element, no folder
// above or of its own.
func validPart(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

// errPart is a file whose project or name the sync does not write.
var errPart = errors.New("not a file directly in a memory folder")

// writeJSON writes a value as indented JSON in one step: written whole under another name, then renamed.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + "." + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}
