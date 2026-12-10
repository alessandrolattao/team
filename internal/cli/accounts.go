package cli

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/accounts"
	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/memsync"
	"github.com/alessandrolattao/team/internal/run"
)

// accountsCmd prints the accounts file, a GitHub owner to its account's folder, and for each account whether it
// is ready on this machine: its folder there, logged in (claude auth status), its 5-hour window not run out.
//
//	team accounts
func accountsCmd(io run.IO, args []string) error {
	if len(args) > 0 {
		return io.Fail(2, "usage: team accounts")
	}
	m, err := accounts.Read()
	if err != nil {
		return io.Fail(1, accounts.File()+" is not valid: "+err.Error())
	}
	if len(m) == 0 {
		io.Println("no owner listed in " + accounts.File() + ": each repository's sessions start on the account of its tech lead on the machine, else on the default one (" + accounts.DefaultName + ")")
		return nil
	}
	states := map[string]accountState{}
	var rows [][]string
	for _, owner := range slices.Sorted(maps.Keys(m)) {
		c := accounts.Config(m[owner])
		st, ok := states[c]
		if !ok {
			st = readAccount(c)
			states[c] = st
		}
		how := "ready"
		if !st.status.Ready {
			how = "not ready: " + st.status.Why
		}
		rows = append(rows, []string{owner, st.name, how})
	}
	for _, l := range aligned(rows) {
		io.Println(l)
	}
	return nil
}

// aligned are the rows as lines, their columns aligned two spaces apart.
func aligned(rows [][]string) []string {
	var width []int
	for _, r := range rows {
		for i, c := range r {
			if i >= len(width) {
				width = append(width, 0)
			}
			width[i] = max(width[i], len([]rune(c)))
		}
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		var b strings.Builder
		for i, c := range r {
			b.WriteString(c)
			if i < len(r)-1 {
				b.WriteString(strings.Repeat(" ", width[i]-len([]rune(c))+2))
			}
		}
		out = append(out, strings.TrimRight(b.String(), " "))
	}
	return out
}

// memoryCmd is the accounts' memory sync on this machine, which the daemon keeps.
//
//	team memory status    for each account it covers (the default one and the accounts file's): its memory
//	                      folders, its last sync with each machine, and the .conflict- files present
func memoryCmd(io run.IO, args []string) error {
	if len(args) != 1 || args[0] != "status" {
		return io.Fail(2, "usage: team memory status")
	}
	m, err := accounts.Read()
	if err != nil {
		io.Println(accounts.File() + " is not valid, only the default account is shown: " + err.Error())
		m = accounts.Map{}
	}
	store := memsync.LoadStore(clusterFile("memory.json"))
	now := clock.Now()
	configs := append([]string{""}, m.Configs()...)
	slices.Sort(configs)
	for _, c := range slices.Compact(configs) {
		name, folder := accounts.Name(c), accounts.Folder(c)
		io.Println(name)
		if !fsx.IsDir(folder) {
			io.Println("  its folder is not on this machine")
			continue
		}
		var rows [][]string
		var conflicts []string
		for _, mem := range fsx.Glob(filepath.Join(folder, "projects", "*", "memory")) {
			if !fsx.IsDir(mem) {
				continue
			}
			project := filepath.Base(filepath.Dir(mem))
			files, _ := os.ReadDir(mem) // a folder gone meanwhile counts none
			n := 0
			for _, f := range files {
				if !f.Type().IsRegular() {
					continue
				}
				n++
				if strings.Contains(f.Name(), ".conflict-") && strings.HasSuffix(f.Name(), ".md") {
					conflicts = append(conflicts, project+"/"+f.Name())
				}
			}
			rows = append(rows, []string{"  memory", project, strconv.Itoa(n) + " files"})
		}
		if len(rows) == 0 {
			rows = append(rows, []string{"  memory", "none"})
		}
		var synced []string
		if a := store.Accounts[name]; a != nil {
			for peer, at := range a.Synced {
				machine := store.Machines[peer]
				if machine == "" {
					machine = peer
				}
				synced = append(synced, machine+"\t"+when(time.Unix(at, 0), now))
			}
		}
		slices.Sort(synced)
		if len(synced) == 0 {
			rows = append(rows, []string{"  synced", "with no machine yet"})
		}
		for _, s := range synced {
			machine, at, _ := strings.Cut(s, "\t")
			rows = append(rows, []string{"  synced", machine, at})
		}
		slices.Sort(conflicts)
		if len(conflicts) == 0 {
			rows = append(rows, []string{"  conflicts", "none"})
		}
		for _, f := range conflicts {
			rows = append(rows, []string{"  conflict", f})
		}
		for _, l := range aligned(rows) {
			io.Println(l)
		}
	}
	return nil
}

// when is a time as the lists show it: its hour within the last day, else its day and hour.
func when(at, now time.Time) string {
	if now.Sub(at) < 24*time.Hour {
		return at.Format("15:04:05")
	}
	return at.Format("Jan 2 15:04")
}
