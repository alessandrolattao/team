package repo

import (
	"strings"
	"testing"

	"github.com/alessandrolattao/team/internal/ojson"
)

// Every form of a remote's URL names its repository, whatever its host and case: the remote of the repository gh
// resolves is found by it.
func TestOfURL(t *testing.T) {
	for _, url := range []string{
		"git@github.com:test/repo.git",
		"ssh://git@github.com/test/repo.git",
		"https://github.com/test/repo",
		"https://github.com/test/repo.git/",
		"github-work:test/repo.git",
		"git@github.com:Test/Repo.git",
	} {
		if got := OfURL(url); !strings.EqualFold(got, "test/repo") {
			t.Errorf("OfURL(%q) = %q, want test/repo whatever its case", url, got)
		}
	}
}

// A # or a % in a branch's name is percent-encoded in its REST path, its / kept: its own deletion, never the one
// of another ref the bare name would name.
func TestBranchRef(t *testing.T) {
	r := &Repo{Full: "test/repo"}
	for branch, want := range map[string]string{
		"fix#1%":     "repos/test/repo/git/refs/heads/fix%231%25",
		"team/fix#1": "repos/test/repo/git/refs/heads/team/fix%231",
		"42-feature": "repos/test/repo/git/refs/heads/42-feature",
		"a b~c.d_e":  "repos/test/repo/git/refs/heads/a%20b~c.d_e",
	} {
		if got := r.BranchRef(branch); got != want {
			t.Errorf("BranchRef(%q) = %q, want %q", branch, got, want)
		}
	}
}

// How comments name a session, from its status.
func TestAddressOfStatus(t *testing.T) {
	for status, want := range map[string]string{
		`{"role":"tech-lead"}`:                "tech lead",
		`{"role":"dev","issue":42}`:           "dev #42",
		`{"role":"review","issue":"42"}`:      "review #42",
		`{"role":"qa","issue":42}`:            "qa #42",
		`{"role":"dev"}`:                      "dev #null",
		`{"role":"spike","topic":"flaky ci"}`: "spike flaky ci",
		`{"role":"planner"}`:                  "team",
		`{}`:                                  "team",
	} {
		o, err := ojson.Parse([]byte(status))
		if err != nil {
			t.Fatal(err)
		}
		if got := AddressOfStatus(o); got != want {
			t.Errorf("AddressOfStatus(%s) = %q, want %q", status, got, want)
		}
	}
}
