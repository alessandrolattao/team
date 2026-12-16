package cli

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/run"
)

// boardStates are the states of a session as the board names them, its groups' titles (hooks/sessions.tsx).
var boardStates = map[string]string{
	"you":     "waiting on you",
	"working": "working",
	"others":  "waiting on others",
	"stuck":   "stuck",
	"idle":    "idle",
}

// boardRoles are the roles in the order the board lists them; any other comes after.
var boardRoles = map[string]int{"tech-lead": 0, "dev": 1, "review": 2, "qa": 3, "spike": 4}

// agentsList is team agents: the agents of every machine of the cluster, as this machine's daemon knows them
// from the machines' presences, the same the boards read. No call to the other machines, to GitHub or to Claude
// Code.
//
//	team agents
//
// Each machine, its name and status as team cluster list writes them, then its sessions not done, live or not,
// one per line: its repository, its role and issue (dev #42, review #42, qa #42, tech lead, spike), its state
// and stage as the board names them, what a stuck one is stuck on, and how long it has been in its state, as the
// board writes it. A gone machine shows its status and no session.
//
//	box-a  on since 13:00
//	  acme/api  tech lead  idle                                 3h
//	  acme/api  dev #42    working  testing                     9m
//	  acme/api  dev #57    stuck    in progress  session ended  2h
//	box-b  gone since 14:30
func agentsList(io run.IO, _ []string) error {
	ans, err := askDaemon(io, request{Op: "list"}, 30*time.Second)
	if err != nil {
		return io.Fail(1, noDaemon(err))
	}
	for _, l := range agentLines(ans.Machines, clock.Now()) {
		io.Println(l)
	}
	return nil
}

// agentLines are the lines of team agents: each machine's line, then one line per session not done of a machine
// not gone, sorted by repository, by role as the board lists them, by issue; the sessions' columns aligned across
// the machines, a column no session fills left out.
func agentLines(ms []listed, now time.Time) []string {
	sessions := make([][][]string, len(ms))
	nameWidth := 0
	var width [6]int
	for i, m := range ms {
		nameWidth = max(nameWidth, len([]rune(m.Machine)))
		if m.Status == cluster.Away || m.Presence == nil {
			continue
		}
		sessions[i] = sessionRows(*m.Presence, now)
		for _, r := range sessions[i] {
			for j, c := range r {
				width[j] = max(width[j], len([]rune(c)))
			}
		}
	}
	var out []string
	for i, m := range ms {
		out = append(out, m.Machine+strings.Repeat(" ", nameWidth-len([]rune(m.Machine))+2)+machineStatus(m, now))
		for _, r := range sessions[i] {
			var cells []string
			for j, c := range r {
				if width[j] == 0 {
					continue
				}
				pad := strings.Repeat(" ", width[j]-len([]rune(c)))
				if j == len(r)-1 {
					cells = append(cells, pad+c) // how long, aligned on its right as the board aligns it
				} else {
					cells = append(cells, c+pad)
				}
			}
			out = append(out, strings.TrimRight("  "+strings.Join(cells, "  "), " "))
		}
	}
	return out
}

// sessionRows are the sessions of a machine's presence, its done ones left out, sorted, each as its columns:
// repository, role and issue, state, stage, what a stuck one is stuck on, how long in its state.
func sessionRows(p cluster.Presence, now time.Time) [][]string {
	type live struct {
		repo string
		cluster.Session
	}
	var all []live
	for _, r := range p.Repos {
		for _, s := range r.Sessions {
			if s.State != "done" {
				all = append(all, live{r.Repo, s})
			}
		}
	}
	rank := func(role string) int {
		if n, ok := boardRoles[role]; ok {
			return n
		}
		return len(boardRoles)
	}
	number := func(issue string) int {
		n, _ := strconv.Atoi(issue) // no number: before the numbers, then by its text
		return n
	}
	slices.SortStableFunc(all, func(a, b live) int {
		return cmp.Or(strings.Compare(a.repo, b.repo), cmp.Compare(rank(a.Role), rank(b.Role)),
			cmp.Compare(number(a.Issue), number(b.Issue)), strings.Compare(a.Issue, b.Issue))
	})
	rows := make([][]string, 0, len(all))
	for _, s := range all {
		age := ""
		if s.Since > 0 {
			age = boardAge(now.Unix() - s.Since)
		}
		detail := ""
		if s.State == "stuck" {
			detail = s.Detail
		}
		rows = append(rows, []string{s.repo, sessionLabel(s.Session), boardState(s.State), s.Stage, detail, age})
	}
	return rows
}

// sessionLabel is a session's role and issue as the board names it: tech lead, spike, dev #42.
func sessionLabel(s cluster.Session) string {
	switch s.Role {
	case "tech-lead":
		return "tech lead"
	case "spike":
		return "spike"
	}
	issue := s.Issue
	if issue == "" {
		issue = "?"
	}
	return s.Role + " #" + issue
}

// boardState is a session's state as the board names it; one its machine does not announce is working, as the
// board takes it, and one the board does not know is left as it is.
func boardState(state string) string {
	if state == "" {
		state = "working"
	}
	if name, ok := boardStates[state]; ok {
		return name
	}
	return state
}

// boardAge is how long a session has been in its state, in seconds, as the board writes it: 9m, 1h, 1h20m.
func boardAge(seconds int64) string {
	minutes := max(0, seconds/60)
	if minutes < 60 {
		return strconv.FormatInt(minutes, 10) + "m"
	}
	hours := strconv.FormatInt(minutes/60, 10) + "h"
	if minutes%60 == 0 {
		return hours
	}
	return hours + strconv.FormatInt(minutes%60, 10) + "m"
}
