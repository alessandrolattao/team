package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The allow list of a settings file, and the file without it, as JSON values.
func allowOf(t *testing.T, settings string) (allow []any, rest map[string]any) {
	t.Helper()
	b, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &rest); err != nil {
		t.Fatalf("%s: %v", settings, err)
	}
	am, _ := rest["autoMode"].(map[string]any)
	allow, _ = am["allow"].([]any)
	delete(am, "allow")
	return allow, rest
}

// whichOf names the rules added.
func whichOf(rules []autoRule) []string {
	var out []string
	for _, r := range rules {
		out = append(out, r.which)
	}
	return out
}

// addRules puts each rule an account's settings lack in its autoMode.allow, keeping the built-in rules ($defaults),
// the list's own entries and every other key of the file, in place of the plugin scripts' rule where it is there,
// and refuses a file whose autoMode.allow cannot take them, leaving it as it is.
func TestAddRules(t *testing.T) {
	push, merge := pushRule.text, mergeRule.text
	for _, tc := range []struct {
		name, before string
		wantAllow    []any
		wantRest     string
		wantAdded    []string
	}{
		{"no settings file: made, with $defaults and the rules", "", []any{"$defaults", push, merge}, `{"autoMode": {}}`, []string{"team push", "team merge"}},
		{"no autoMode: the rules after $defaults, every other key as it was",
			`{"model":"opus","permissions":{"allow":["Bash(ls)"]},"env":{"A":"1"}}`,
			[]any{"$defaults", push, merge}, `{"model":"opus","permissions":{"allow":["Bash(ls)"]},"env":{"A":"1"},"autoMode":{}}`, []string{"team push", "team merge"}},
		{"an allow list with entries, beside other autoMode keys: kept, the rules at the end",
			`{"theme":"dark","autoMode":{"environment":["$defaults","Source control: example.org/team"],"allow":["$defaults","Deploying to staging is allowed"],"soft_deny":["$defaults"]},"hooks":{}}`,
			[]any{"$defaults", "Deploying to staging is allowed", push, merge},
			`{"theme":"dark","autoMode":{"environment":["$defaults","Source control: example.org/team"],"soft_deny":["$defaults"]},"hooks":{}}`, []string{"team push", "team merge"}},
		{"a list without $defaults stays the user's: only the rules added",
			`{"autoMode":{"allow":["Deploying to staging is allowed"]}}`,
			[]any{"Deploying to staging is allowed", push, merge}, `{"autoMode":{}}`, []string{"team push", "team merge"}},
		{"one rule there: only the other added",
			`{"autoMode":{"allow":["$defaults","` + push + `"]}}`,
			[]any{"$defaults", push, merge}, `{"autoMode":{}}`, []string{"team merge"}},
		{"the scripts' rules: each replaced in place, the rest as it was",
			`{"autoMode":{"allow":["$defaults","` + pushRule.old + `","Bash(make)","` + mergeRule.old + `"]}}`,
			[]any{"$defaults", push, "Bash(make)", merge}, `{"autoMode":{}}`, []string{"team push", "team merge"}},
		{"allow false: the list made", `{"autoMode":{"allow":false}}`, []any{"$defaults", push, merge}, `{"autoMode":{}}`, []string{"team push", "team merge"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := filepath.Join(t.TempDir(), "settings.json")
			if tc.before != "" {
				if err := os.WriteFile(settings, []byte(tc.before), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			added, err := addRules(settings, pushRule, mergeRule)
			if err != nil {
				t.Fatal(err)
			}
			if got := whichOf(added); !reflect.DeepEqual(got, tc.wantAdded) {
				t.Errorf("added %v, want %v", got, tc.wantAdded)
			}
			allow, rest := allowOf(t, settings)
			if !reflect.DeepEqual(allow, tc.wantAllow) {
				t.Errorf("allow %q, want %q", allow, tc.wantAllow)
			}
			var want map[string]any
			if err := json.Unmarshal([]byte(tc.wantRest), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(rest, want) {
				t.Errorf("the rest of the file %v, want %v", rest, want)
			}
			// Run again: nothing to add, the file as it is now.
			before, _ := os.ReadFile(settings)
			if again, err := addRules(settings, pushRule, mergeRule); err != nil || len(again) != 0 {
				t.Errorf("again: added %v, %v; want none", whichOf(again), err)
			}
			if after, _ := os.ReadFile(settings); string(after) != string(before) {
				t.Errorf("again: the file changed")
			}
		})
	}
}

// A file whose autoMode.allow cannot take the rules is refused, and left as it is.
func TestAddRulesRefused(t *testing.T) {
	for _, before := range []string{`{"model": `, `[1, 2]`, `{"autoMode": []}`, `{"autoMode": {"allow": true}}`, `{"autoMode": {"allow": "all"}}`} {
		dir := t.TempDir()
		settings := filepath.Join(dir, "settings.json")
		if err := os.WriteFile(settings, []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
		added, err := addRules(settings, pushRule, mergeRule)
		if !errors.Is(err, errNotAllowList) || len(added) != 0 {
			t.Errorf("%s: added %v, err %v; want errNotAllowList", before, whichOf(added), err)
		}
		if after, _ := os.ReadFile(settings); string(after) != before {
			t.Errorf("%s: the file changed to %s", before, after)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("%s: %d files left in its folder, want 1", before, len(entries))
		}
	}
}

// A settings file that is a link (a dotfiles folder) stays a link, and its target gets the rules.
func TestAddRulesLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles-settings.json")
	if err := os.WriteFile(target, []byte(`{"model":"opus"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := addRules(settings, pushRule, mergeRule); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(settings); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Errorf("settings.json is no longer a link")
	}
	if allow, _ := allowOf(t, target); !reflect.DeepEqual(allow, []any{"$defaults", pushRule.text, mergeRule.text}) {
		t.Errorf("the link's target: allow %q", allow)
	}
	if st, _ := os.Stat(target); st.Mode().Perm() != 0o600 {
		t.Errorf("the link's target: mode %v, want 0600", st.Mode().Perm())
	}
}
