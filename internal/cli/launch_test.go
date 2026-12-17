package cli

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/alessandrolattao/team"
)

// sessionSettings, the --settings a session starts with, give it its repository's GH_REPO and the start's own PATH
// in env, as Claude Code's settings spell it.
func TestSessionSettings(t *testing.T) {
	if got, want := sessionSettings("test/repo", "/home/u/.bun/bin:/usr/bin"), `{"env":{"GH_REPO":"test/repo","PATH":"/home/u/.bun/bin:/usr/bin"}}`; got != want {
		t.Errorf("sessionSettings = %s, want %s", got, want)
	}
}

// brief records what filled each brief: every placeholder the brief names, in the order it first names them, with
// its value, and nothing it does not name.
func TestBriefRecordsItsPlaceholders(t *testing.T) {
	placeholder := regexp.MustCompile(`\{\{([A-Z_]+)\}\}`)
	for _, file := range []string{"dev.md", "reviewer.md", "qa.md", "spike.md"} {
		template, err := team.Brief(file)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		fill := map[string]string{"NOT_IN_ANY_BRIEF": "stray"}
		for _, m := range placeholder.FindAllStringSubmatch(template, -1) {
			if !slices.Contains(want, m[1]) {
				want = append(want, m[1])
				fill[m[1]] = "value of " + m[1]
			}
		}
		if len(want) == 0 {
			t.Fatalf("%s names no placeholder", file)
		}
		text, filled, err := brief(file, fill)
		if err != nil {
			t.Fatal(err)
		}
		if got := filled.Keys(); !slices.Equal(got, want) {
			t.Errorf("%s: recorded %v, want %v", file, got, want)
		}
		for _, k := range want {
			if got := filled.String(k); got != "value of "+k {
				t.Errorf("%s: %s recorded as %q", file, k, got)
			}
		}
		if strings.Contains(text, "{{") {
			t.Errorf("%s: a placeholder left unfilled", file)
		}
	}
}
