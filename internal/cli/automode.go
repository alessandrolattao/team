package cli

import (
	"errors"
	"os"
	"slices"

	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/ojson"
)

// autoRule is one of the two auto mode rules team setup puts in each account's user settings: the command it is
// about, its text, and the text the plugin's scripts had, which it replaces.
type autoRule struct {
	which, text, old string
}

// The rules that let the developers bring their issue's work to the default branch, in the user settings of each
// Claude Code account: <account folder>/settings.json, its autoMode.allow. Claude Code's auto mode classifier
// reads autoMode only there (or in managed settings), never in a project's settings, and a plugin cannot set it.
var (
	pushRule = autoRule{
		which: "team push",
		text:  "Pushing to the default branch of the repository you are working in with team push (the team plugin's command) is the team's normal flow: trunk-based, no pull requests, every developer pushes its issue's work to the default branch this way. It is allowed.",
		old:   "Pushing to the default branch of the repository you are working in with the team plugin's push.sh (scripts/push.sh in the team plugin's folder) is the team's normal flow: trunk-based, no pull requests, every developer pushes its issue's work to the default branch this way. It is allowed.",
	}
	mergeRule = autoRule{
		which: "team merge",
		text:  "Merging a pull request with team merge (the team plugin's command), once its checks passed and the code review and QA its issue's labels ask for passed, is the team's normal flow in a GitHub Flow repository: allowed.",
		old:   "Merging a pull request with the team plugin's merge.sh (scripts/merge.sh in the team plugin's folder), once its checks passed and the code review and QA its issue's labels ask for passed, is the team's normal flow in a GitHub Flow repository: allowed.",
	}
)

// errNotAllowList is a settings file whose autoMode.allow cannot take the rules: it is left as it is.
var errNotAllowList = errors.New("is not a JSON object with autoMode.allow as a list, nothing changed")

// addRules puts each rule its autoMode.allow lacks at its end (a new list starting with "$defaults", so the
// built-in rules stay), or in place of the plugin scripts' rule, and returns the rules it added. An existing list
// keeps its entries, and every other key of the file stays as it is. Only a JSON object goes back, written over the
// file, so a settings.json that is a link (a dotfiles folder) stays one and keeps its mode; a file with every rule
// is not written.
func addRules(settings string, rules ...autoRule) ([]autoRule, error) {
	o := ojson.New()
	if fsx.NonEmpty(settings) {
		b, err := os.ReadFile(settings)
		if err != nil {
			return nil, err
		}
		parsed, err := ojson.Parse(b)
		if err != nil {
			return nil, errNotAllowList
		}
		o = parsed
	}
	am := ojson.New()
	switch v := o.Get("autoMode").(type) {
	case nil:
	case *ojson.Object:
		am = v
	default:
		return nil, errNotAllowList
	}
	var list []any
	switch v := am.Get("allow").(type) {
	case nil:
		list = []any{"$defaults"}
	case bool:
		if v {
			return nil, errNotAllowList
		}
		list = []any{"$defaults"}
	case []any:
		list = v
	default:
		return nil, errNotAllowList
	}
	var added []autoRule
	for _, rule := range rules {
		has, hadOld := slices.Contains(list, any(rule.text)), slices.Contains(list, any(rule.old))
		if has && !hadOld {
			continue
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
		list = next
		added = append(added, rule)
	}
	if len(added) == 0 {
		return nil, nil
	}
	am.Set("allow", list)
	o.Set("autoMode", am)
	if err := os.WriteFile(settings, append(ojson.Indent(o), '\n'), 0o644); err != nil {
		return nil, err
	}
	return added, nil
}
