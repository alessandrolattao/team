package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/alessandrolattao/team/internal/run"
)

// help is what the command prints with these arguments, and the error it ends with.
func help(t *testing.T, root *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var b bytes.Buffer
	root.SetOut(&b)
	root.SetErr(&b)
	root.SetArgs(args)
	err := root.Execute()
	return b.String(), err
}

// sections are the commands team --help lists, each with the title of the section it is in.
func sections(out string) map[string]string {
	in := map[string]string{}
	title := ""
	for l := range strings.SplitSeq(out, "\n") {
		switch {
		case l == "":
			title = ""
		case !strings.HasPrefix(l, " "):
			title = l
		case title != "" && title != "Usage:" && title != "Flags:":
			in[strings.Fields(l)[0]] = title
		}
	}
	return in
}

// team --help lists every command it shows in its group, the groups in their order, and none of the commands only
// the daemon, the hooks and other team commands run. A command in a group that is not defined would panic here.
func TestRootHelp(t *testing.T) {
	root := Root()
	out, err := help(t, root, "--help")
	if err != nil {
		t.Fatalf("team --help: %v", err)
	}
	at := -1
	for _, g := range groups {
		i := strings.Index(out, "\n"+g.Title+"\n")
		if i < 0 || i < at {
			t.Fatalf("team --help: group %q missing or out of order:\n%s", g.Title, out)
		}
		at = i
	}
	if strings.Contains(out, "Additional Commands:") || strings.Contains(out, "Available Commands:") {
		t.Errorf("team --help lists commands in no group:\n%s", out)
	}
	listed := sections(out)
	title := map[string]string{}
	for _, g := range groups {
		title[g.ID] = g.Title
	}
	var hiddenOnes []string
	for _, c := range root.Commands() {
		if c.Hidden {
			hiddenOnes = append(hiddenOnes, c.Name())
			if _, ok := listed[c.Name()]; ok {
				t.Errorf("team --help lists the hidden command %s", c.Name())
			}
			continue
		}
		if c.GroupID == "" || title[c.GroupID] == "" {
			t.Errorf("%s is in no group of team --help (%q)", c.Name(), c.GroupID)
			continue
		}
		if listed[c.Name()] != title[c.GroupID] {
			t.Errorf("team --help lists %s under %q, want %q", c.Name(), listed[c.Name()], title[c.GroupID])
		}
	}
	slices.Sort(hiddenOnes)
	if want := []string{"dispatch", "hook", "resume-agents", "start-qa", "start-review"}; !slices.Equal(hiddenOnes, want) {
		t.Errorf("hidden commands %v, want %v", hiddenOnes, want)
	}
	if listed["help"] != title["machines"] {
		t.Errorf("help under %q, want %q", listed["help"], title["machines"])
	}
	for _, gone := range []string{"mode", "automode"} {
		if c, _, err := root.Find([]string{gone}); err == nil && c != root {
			t.Errorf("team %s still exists", gone)
		}
	}
}

// --help and -h, anywhere among a command's arguments, print its help, its usage line as its Use gives it, and run
// nothing; an argument that only contains them runs the command.
func TestCommandHelpRunsNothing(t *testing.T) {
	ran := 0
	root := &cobra.Command{Use: "team", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(command(`x "<what>"`, "Does x", func(_ run.IO, _ []string) error {
		ran++
		return nil
	}))
	for _, args := range [][]string{{"x", "--help"}, {"x", "-h"}, {"x", "now", "--help"}, {"help", "x"}} {
		out, err := help(t, root, args...)
		if err != nil || ran != 0 {
			t.Fatalf("team %v: err %v, ran %d times", args, err, ran)
		}
		if want := "Does x\n\nUsage:\n  team x \"<what>\"\n\nFlags:\n  -h, --help   help for x\n"; out != want {
			t.Errorf("team %v printed\n%s\nwant\n%s", args, out, want)
		}
	}
	if _, err := help(t, root, "x", "fixed --help"); err != nil || ran != 1 {
		t.Errorf(`team x "fixed --help": err %v, ran %d times, want once`, err, ran)
	}
}

// Every command of team prints its own usage line in its help: team <name> and its arguments, as its usage error
// says them, with no [flags] of cobra's.
func TestUseLines(t *testing.T) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			if sub.HasSubCommands() {
				walk(sub)
				continue
			}
			line := sub.UseLine()
			if !strings.HasPrefix(line+" ", sub.CommandPath()+" ") || strings.Contains(line, "[flags]") || !sub.DisableFlagParsing {
				t.Errorf("%s: usage line %q", sub.CommandPath(), line)
			}
		}
	}
	walk(Root())
}
