package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// autoRule is one of the two auto mode rules: the command it is about, what the developers do with it, the
// word of team automode that names it, the folder of its answers, its text, and the text the plugin's scripts
// had, which add replaces.
type autoRule struct {
	which, does, word, answers, text, old string
}

var (
	pushRule = autoRule{
		which:   "team push",
		does:    "push with team push",
		answers: "automode-answer",
		text:    "Pushing to the default branch of the repository you are working in with team push (the team plugin's command) is the team's normal flow: trunk-based, no pull requests, every developer pushes its issue's work to the default branch this way. It is allowed.",
		old:     "Pushing to the default branch of the repository you are working in with the team plugin's push.sh (scripts/push.sh in the team plugin's folder) is the team's normal flow: trunk-based, no pull requests, every developer pushes its issue's work to the default branch this way. It is allowed.",
	}
	mergeRule = autoRule{
		which:   "team merge",
		does:    "merge with team merge",
		word:    "merge ",
		answers: "automode-answer-merge",
		text:    "Merging a pull request with team merge (the team plugin's command), once its checks passed and the code review and QA its issue's labels ask for passed, is the team's normal flow in a GitHub Flow repository: allowed.",
		old:     "Merging a pull request with the team plugin's merge.sh (scripts/merge.sh in the team plugin's folder), once its checks passed and the code review and QA its issue's labels ask for passed, is the team's normal flow in a GitHub Flow repository: allowed.",
	}
)

// automode is the auto mode rules that let the developers bring their issue's work to the default branch, in the
// user settings of the Claude Code account it runs in: ${CLAUDE_CONFIG_DIR:-$HOME/.claude}/settings.json, its
// autoMode.allow. Claude Code's auto mode classifier reads autoMode only there (or in managed settings), never
// in a project's settings, and a plugin cannot set it. Two rules, each with its own check, answer and add:
//
//	team automode ...         the one for team push
//	team automode merge ...   the one for team merge, offered only on a machine where a repository's mode (team
//	                          mode) is pr or an open issue of the repository it runs in carries the label pr
//
// Their commands:
//
//	check       prints one line when the account's autoMode.allow lacks the rule and the user was never asked
//	            about it for this account, with the rule and what to do; nothing otherwise
//	asked yes|no
//	            records the user's answer for this account, in the team's state, so it is asked once
//	add         puts the rule in the account's autoMode.allow, once, in place of the rule the plugin's scripts
//	            had when it is there. A list made here starts with "$defaults", so the built-in rules stay; an
//	            existing list keeps its entries, and every other key of the file stays as it is. The user runs
//	            it, in their own session (! team automode add): the classifier refuses an agent that changes its
//	            own auto mode settings.
func automode(io run.IO, args []string) error {
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if config == "" {
		config = filepath.Join(os.Getenv("HOME"), ".claude")
	}
	settings := filepath.Join(config, "settings.json")
	usage := func() error { return io.Fail(2, "usage: team automode [merge] check | asked yes|no | add") }
	rule := pushRule
	if arg(args, 0) == "merge" {
		rule = mergeRule
		args = args[1:]
	}
	// The user's answer, one file per account, named after its config folder (as the plan usage, team dispatch).
	answerFile := filepath.Join(state.TeamState(), rule.answers, strings.ReplaceAll(config, "/", "_"))
	switch arg(args, 0) {
	case "check":
		if fsx.NonEmpty(answerFile) || hasRule(settings, rule.text) || !offered(io, rule) {
			return nil
		}
		io.Println(settings + " lacks the auto mode rule that lets the developers " + rule.does + `: "` + rule.text + `". Ask the user whether to add it, then: team automode ` + rule.word + "asked yes|no")
	case "asked":
		answer := arg(args, 1)
		if answer != "yes" && answer != "no" {
			return io.Fail(2, "usage: team automode "+rule.word+"asked yes|no")
		}
		if err := os.MkdirAll(filepath.Dir(answerFile), 0o755); err != nil {
			return io.Fail(1, err.Error())
		}
		if err := fsx.WriteAtomic(answerFile, answerFile+"."+strconv.Itoa(os.Getpid()), answer+"\n"); err != nil {
			return io.Fail(1, err.Error())
		}
		if rule.word == "" {
			io.Println("auto mode rule, account " + config + ": the user's answer is recorded (" + answer + ")")
		} else {
			io.Println("auto mode rule for " + rule.which + ", account " + config + ": the user's answer is recorded (" + answer + ")")
		}
	case "add":
		return addRule(io, config, settings, rule)
	default:
		return usage()
	}
	return nil
}

// offered tells whether the rule is offered: the push rule always; the merge rule where GitHub Flow is used, a
// repository's mode on this machine, or an open issue with the label pr. Issues that cannot be read are no
// reason to offer it.
func offered(io run.IO, rule autoRule) bool {
	if rule.word == "" {
		return true
	}
	for _, f := range fsx.Glob(filepath.Join(state.TeamState(), "repos", "*", "mode")) {
		if slices.Contains(fsx.Lines(f), "pr") {
			return true
		}
	}
	res := gh.Run(io.Cwd, "issue", "list", "--label", "pr", "--state", "open", "--limit", "1", "--json", "number", "--jq", "length")
	n, ok := fsx.Digits(res.Out())
	return res.OK() && ok && n > 0
}

// allowList is the settings' autoMode.allow, and whether the file reads as a JSON object.
func allowList(settings string) (*ojson.Object, []any, bool) {
	b, err := os.ReadFile(settings)
	if err != nil {
		return nil, nil, false
	}
	o, err := ojson.Parse(b)
	if err != nil {
		return nil, nil, false
	}
	am, _ := o.Get("autoMode").(*ojson.Object)
	if am == nil {
		return o, nil, true
	}
	list, _ := am.Get("allow").([]any)
	return o, list, true
}

// hasRule tells whether the account's autoMode.allow holds the rule. A missing or unreadable file does not.
func hasRule(settings, text string) bool {
	_, list, ok := allowList(settings)
	return ok && slices.Contains(list, any(text))
}

// addRule puts the rule at the end of autoMode.allow (a new list starting with "$defaults"), or in place of the
// plugin scripts' rule. Only a JSON object goes back, written over the file, so a settings.json that is a link
// (a dotfiles folder) stays one and keeps its mode.
func addRule(io run.IO, config, settings string, rule autoRule) error {
	refuse := func() error {
		return io.Fail(1, settings+" is not a JSON object with autoMode.allow as a list: nothing changed")
	}
	o := ojson.New()
	if fsx.NonEmpty(settings) {
		b, err := os.ReadFile(settings)
		if err != nil {
			return refuse()
		}
		parsed, err := ojson.Parse(b)
		if err != nil {
			return refuse()
		}
		o = parsed
	}
	am := ojson.New()
	switch v := o.Get("autoMode").(type) {
	case nil:
	case *ojson.Object:
		am = v
	default:
		return refuse()
	}
	var list []any
	switch v := am.Get("allow").(type) {
	case nil:
		list = []any{"$defaults"}
	case bool:
		if v {
			return refuse()
		}
		list = []any{"$defaults"}
	case []any:
		list = v
	default:
		return refuse()
	}
	has, hadOld := slices.Contains(list, any(rule.text)), slices.Contains(list, any(rule.old))
	if has && !hadOld {
		io.Println(settings + " already has the auto mode rule for " + rule.which)
		return nil
	}
	var next []any
	for _, e := range list {
		if e == any(rule.old) {
			if !has {
				next = append(next, rule.text)
				has = true
			}
			continue
		}
		next = append(next, e)
	}
	if !has {
		next = append(next, rule.text)
	}
	am.Set("allow", next)
	o.Set("autoMode", am)
	if err := os.MkdirAll(config, 0o755); err != nil {
		return io.Fail(1, err.Error())
	}
	if err := os.WriteFile(settings, append(ojson.Indent(o), '\n'), 0o644); err != nil {
		return io.Fail(1, err.Error())
	}
	io.Println("the auto mode rule for " + rule.which + " is now in " + settings)
	return nil
}
