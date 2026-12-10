package cli

import (
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/accounts"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// marketplace is the plugin's marketplace, as `claude plugin install team --marketplace` names its source.
const marketplace = "alessandrolattao/team"

// setup sets this machine up for the cluster, in one step: the user runs it in a terminal, after the plugin's first
// install here, since the firewall's sudo asks its password there. One line per step with its outcome; run again,
// it changes only what is missing.
//
//  1. The firewall: when firewalld runs, mDNS and the cluster's port (47100, or TEAM_PORT), TCP and UDP, in its
//     default zone; when one is missing, sudo adds them all, permanently, and reloads firewalld, then the daemon
//     restarts on the new rules when it runs (one stopped by hand stays stopped). With no firewalld running it
//     changes nothing and says what to open where another firewall runs.
//  2. The accounts, the default one and the accounts file's: on each whose folder is here, the plugin when it is
//     not installed (claude plugin install, on that account); then the two auto mode rules, for team push and team
//     merge, in its settings.json when it lacks them (addRules), one line for each added; then whether each is
//     logged in, and for one that is not, how to log in. One whose folder is missing is said so.
//
// It exits 0 when the firewall and every account are ready (folder here, plugin installed, auto mode rules there,
// logged in), 1 otherwise, with what is left.
//
//	team setup
func setup(io run.IO, args []string) error {
	if len(args) > 0 {
		return io.Fail(2, "usage: team setup")
	}
	port, err := clusterPort()
	if err != nil {
		return io.Fail(2, "team setup: "+err.Error())
	}
	var left []string
	if !setupFirewall(io, port) {
		left = append(left, "the firewall")
	}
	left = append(left, setupAccounts(io)...)
	if len(left) > 0 {
		io.Println("left: " + strings.Join(left, "; "))
		return run.Exit(1)
	}
	io.Println("ready: this machine is set up for the cluster")
	return nil
}

// setupFirewall is step 1. It tells whether the firewall is ready: mDNS and the port open in firewalld's default
// zone, or no firewalld running.
func setupFirewall(io run.IO, port int) bool {
	p := strconv.Itoa(port)
	what := "mDNS and port " + p + " (TCP and UDP)"
	if strings.TrimSpace(proc.Run("", "firewall-cmd", "--state").Stdout) != "running" {
		io.Println("firewall: no firewalld running, nothing changed: where a firewall runs, open port " + p + " (TCP and UDP) and mDNS (UDP 5353) to the LAN")
		return true
	}
	open := true
	for _, q := range []string{"--query-service=mdns", "--query-port=" + p + "/tcp", "--query-port=" + p + "/udp"} {
		if !proc.Run("", "firewall-cmd", q).OK() {
			open = false
		}
	}
	if open {
		io.Println("firewall: " + what + " already open in firewalld's default zone")
		return true
	}
	for _, c := range [][]string{
		{"firewall-cmd", "--permanent", "--add-service=mdns", "--add-port=" + p + "/tcp", "--add-port=" + p + "/udp"},
		{"firewall-cmd", "--reload"},
	} {
		// sudo asks its password on the terminal, not on this input.
		if r := (proc.Cmd{Stdin: io.In}).Run("sudo", c...); !r.OK() {
			io.Println("firewall: " + what + " not opened: sudo " + strings.Join(c, " ") + ": " + firstLineOf(r))
			return false
		}
	}
	io.Println("firewall: " + what + " opened in firewalld's default zone")
	// Only a daemon that runs, as team update restarts it: one stopped by hand stays stopped.
	if !serviceActive() && !daemonRunning() {
		io.Println("daemon: not running, left as it is")
		return true
	}
	if r := daemonRestart(); !r.OK() {
		io.Println("daemon: not restarted: " + firstLineOf(r))
	} else {
		io.Println("daemon: restarted on the new rules")
	}
	return true
}

// setupAccounts is step 2. It returns what is left of the accounts, none when every one is ready.
func setupAccounts(io run.IO) []string {
	var left []string
	m, err := accounts.Read()
	if err != nil {
		io.Println("accounts: " + accounts.File() + " is not valid, only the default account is set up: " + err.Error())
		left = append(left, "the accounts file")
		m = accounts.Map{}
	}
	configs := append([]string{""}, m.Configs()...)
	slices.Sort(configs)
	configs = slices.Compact(configs)
	var here []string
	for _, c := range configs {
		name := accounts.Name(c)
		if !fsx.IsDir(accounts.Folder(c)) {
			io.Println("account " + name + ": its folder is missing, nothing set up on it")
			left = append(left, "the folder of "+name)
			continue
		}
		here = append(here, c)
		if v := state.NewestPlugin(homeOf(c)); v != "" {
			io.Println("account " + name + ": plugin already installed (" + filepath.Base(v) + ")")
			continue
		}
		r := proc.Cmd{Env: envOf(c)}.Run("claude", "plugin", "install", "team", "--marketplace", marketplace)
		if v := state.NewestPlugin(homeOf(c)); v != "" {
			io.Println("account " + name + ": plugin installed (" + filepath.Base(v) + ")")
			continue
		}
		io.Println("account " + name + ": plugin not installed: " + firstLineOf(r))
		left = append(left, "the plugin on "+name)
	}
	for _, c := range here {
		if !setupRules(io, c) {
			left = append(left, "the auto mode rules of "+accounts.Name(c))
		}
	}
	for _, c := range here {
		name := accounts.Name(c)
		if loggedIn(c) {
			io.Println("account " + name + ": logged in")
			continue
		}
		// The default account is the one Claude Code reads with no CLAUDE_CONFIG_DIR (accounts.Config).
		login := "claude"
		if c != "" {
			login = "CLAUDE_CONFIG_DIR=" + c + " claude"
		}
		io.Println("account " + name + ": not logged in: run " + login + ", then /login")
		left = append(left, "the login of "+name)
	}
	return left
}

// setupRules puts the auto mode rules the account's settings.json lacks, one line for each added. It tells whether
// the account has them now; a settings file it cannot read or write is said so and left as it is.
func setupRules(io run.IO, config string) bool {
	name := accounts.Name(config)
	settings := filepath.Join(accounts.Folder(config), "settings.json")
	added, err := addRules(settings, pushRule, mergeRule)
	if errors.Is(err, errNotAllowList) {
		io.Println("account " + name + ": auto mode rules not added: " + settings + " " + err.Error())
		return false
	}
	if err != nil {
		io.Println("account " + name + ": auto mode rules not added: " + err.Error())
		return false
	}
	for _, rule := range added {
		io.Println("account " + name + ": auto mode rule for " + rule.which + " added")
	}
	return true
}
