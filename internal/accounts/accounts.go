// Package accounts is the Claude Code account each repository's sessions start on. The user's accounts file,
// ${XDG_CONFIG_HOME:-~/.config}/team/accounts.json, maps a GitHub owner to its account's folder:
//
//	{"acme": "~/.claude-acme"}
//
// A listed owner always uses its account, never another; an owner not listed uses the account of its tech lead on
// the machine, else the default one (~/.claude). An account is named across machines by its folder, with ~ for
// the home.
package accounts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// DefaultName is the default account's folder as the machines name it: the one Claude Code uses with no
// CLAUDE_CONFIG_DIR.
const DefaultName = "~/.claude"

// File is ${XDG_CONFIG_HOME:-$HOME/.config}/team/accounts.json.
func File() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(base, "team", "accounts.json")
}

// Map is a GitHub owner to its account's folder, as the file writes it.
type Map map[string]string

// Parse reads the accounts file's text: one object, each owner to a folder that is absolute or starts with ~.
func Parse(text []byte) (Map, error) {
	var m Map
	if err := json.Unmarshal(text, &m); err != nil {
		return nil, errors.New("not one object of a GitHub owner to its account folder: " + err.Error())
	}
	if m == nil {
		return nil, errors.New("not one object of a GitHub owner to its account folder")
	}
	for owner, folder := range m {
		if owner == "" {
			return nil, errors.New("an empty owner")
		}
		if !filepath.IsAbs(Expand(folder)) {
			return nil, errors.New(owner + ": " + folder + " is not a folder that is absolute or starts with ~")
		}
	}
	return m, nil
}

// Read reads the accounts file: none listed when there is none, an error when it is not valid.
func Read() (Map, error) {
	m, _, err := Load()
	return m, err
}

// Load reads the accounts file as Read does, and tells whether it is there.
func Load() (m Map, there bool, err error) {
	b, err := os.ReadFile(File())
	if errors.Is(err, os.ErrNotExist) {
		return Map{}, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	m, err = Parse(b)
	return m, true, err
}

// home is the user's home folder.
func home() string { return os.Getenv("HOME") }

// Expand is a folder with its leading ~ made the home.
func Expand(folder string) string {
	switch {
	case folder == "~":
		return home()
	case strings.HasPrefix(folder, "~/"):
		return filepath.Join(home(), folder[2:])
	}
	if folder == "" {
		return ""
	}
	return filepath.Clean(folder)
}

// Name is an account's folder as the machines name it: ~ for the home. config is CLAUDE_CONFIG_DIR, "" for the
// default account.
func Name(config string) string {
	if config == "" {
		return DefaultName
	}
	f, h := Expand(config), home()
	switch {
	case f == h:
		return "~"
	case h != "" && strings.HasPrefix(f, h+"/"):
		return "~/" + f[len(h)+1:]
	}
	return f
}

// Config is the CLAUDE_CONFIG_DIR an account's folder starts a session with: "" for the default account, which
// Claude Code reads with no CLAUDE_CONFIG_DIR (its .claude.json beside the folder, in the home).
func Config(folder string) string {
	f := Expand(folder)
	if f == Expand(DefaultName) {
		return ""
	}
	return f
}

// Folder is the account's folder itself: CLAUDE_CONFIG_DIR, or ~/.claude for the default one.
func Folder(config string) string { return Expand(Name(config)) }

// Of is the folder of the owner's account and whether the file lists it, whatever the case of the owner (GitHub's
// owners are).
func (m Map) Of(owner string) (string, bool) {
	if f, ok := m[owner]; ok {
		return f, true
	}
	for o, f := range m {
		if strings.EqualFold(o, owner) {
			return f, true
		}
	}
	return "", false
}

// Owners are the owners the file lists for that account (named as Name names it), sorted.
func (m Map) Owners(name string) []string {
	var out []string
	for o, f := range m {
		if Name(Config(f)) == name {
			out = append(out, o)
		}
	}
	slices.Sort(out)
	return out
}

// Configs are the accounts the file lists, as CLAUDE_CONFIG_DIR ("" for the default one), each once, sorted.
func (m Map) Configs() []string {
	var out []string
	for _, f := range m {
		if c := Config(f); !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

// Choose is the account a session of that repository (<owner>/<name>) starts on, as CLAUDE_CONFIG_DIR ("" the
// default one): the folder the file lists for its owner; else the account of its tech lead on this machine
// (techLead: its CLAUDE_CONFIG_DIR; hasTechLead: one is registered here); else the default one.
func Choose(m Map, full, techLead string, hasTechLead bool) string {
	owner, _, _ := strings.Cut(full, "/")
	if f, ok := m.Of(owner); ok {
		return Config(f)
	}
	if hasTechLead {
		return techLead
	}
	return ""
}

// Status is how an account stands on a machine: ready, or why not.
type Status struct {
	Ready bool
	Why   string // why it is not ready; "" when it is
}

// Check is how an account stands from what was read of it: ready when its folder exists, claude auth status says
// it is logged in, and its 5-hour window has not run out (resets: when it resets, "" when unknown).
func Check(folderExists, loggedIn, runOut bool, resets string) Status {
	switch {
	case !folderExists:
		return Status{Why: "its folder does not exist"}
	case !loggedIn:
		return Status{Why: "not logged in"}
	case runOut && resets != "":
		return Status{Why: "its 5-hour window ran out, until " + resets}
	case runOut:
		return Status{Why: "its 5-hour window ran out"}
	}
	return Status{Ready: true}
}
