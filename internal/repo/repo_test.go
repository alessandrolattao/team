package repo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/run"
)

// Every form of a remote's URL names its repository, whatever its host and case: origin's names the team's
// repository.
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

// The base a head was cut from is the remote's default branch with the fewest commits up to the head; origin wins
// a tie, so a branch cut from a default branch both remotes have is read against origin's; else the first listed.
func TestNearest(t *testing.T) {
	for _, c := range []struct {
		name  string
		bases []Base
		want  Base
		found bool
	}{
		{"none", nil, Base{}, false},
		{"one", []Base{{"origin", "main", 3}}, Base{"origin", "main", 3}, true},
		{"the fewest wins", []Base{{"origin", "main", 40}, {"upstream", "main", 2}}, Base{"upstream", "main", 2}, true},
		{"origin wins a tie, listed first", []Base{{"origin", "main", 2}, {"upstream", "main", 2}}, Base{"origin", "main", 2}, true},
		{"origin wins a tie, listed last", []Base{{"upstream", "trunk", 2}, {"origin", "main", 2}}, Base{"origin", "main", 2}, true},
		{"origin loses with more", []Base{{"origin", "main", 3}, {"upstream", "main", 2}}, Base{"upstream", "main", 2}, true},
		{"a tie without origin: the first listed", []Base{{"fork", "main", 1}, {"upstream", "main", 1}}, Base{"fork", "main", 1}, true},
		{"none ahead", []Base{{"upstream", "main", 5}, {"origin", "main", 0}}, Base{"origin", "main", 0}, true},
	} {
		got, found := Nearest(c.bases)
		if got != c.want || found != c.found {
			t.Errorf("%s: Nearest(%v) = %v, %v; want %v, %v", c.name, c.bases, got, found, c.want, c.found)
		}
	}
}

// A remote's default branch is the one its HEAD names in git ls-remote --symref <remote> HEAD; none when it
// names none (a remote with no HEAD, an empty answer).
func TestDefaultBranchOf(t *testing.T) {
	for out, want := range map[string]string{
		"ref: refs/heads/main\tHEAD\n0123456789abcdef0123456789abcdef01234567\tHEAD\n":      "main",
		"ref: refs/heads/release/2\tHEAD\r\n0123456789abcdef0123456789abcdef01234567\tHEAD": "release/2",
		"0123456789abcdef0123456789abcdef01234567\tHEAD\n":                                  "",
		"ref: refs/tags/v1\tHEAD\n":                                                         "",
		"ref: refs/heads/main\trefs/heads/other\n":                                          "",
		"": "",
	} {
		if got := DefaultBranchOf(out); got != want {
			t.Errorf("DefaultBranchOf(%q) = %q, want %q", out, got, want)
		}
	}
}

// A pull request's checks as gh pr checks --json name,state,bucket gives them: green when every one passed or
// was skipped; failed at once on one that failed or was cancelled, naming only those, even with others pending;
// pending, naming those, while none failed; none when gh reports none; unread, with gh's first line, otherwise.
func TestChecksOf(t *testing.T) {
	for _, c := range []struct {
		name, stdout, stderr, bad string
		got                       int
	}{
		{"every one passed or was skipped", `[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"docs","state":"SKIPPED","bucket":"skipping"},{"name":"lint","state":"NEUTRAL","bucket":"skipping"}]`, "", "", ChecksGreen},
		{"one pending", `[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"test","state":"IN_PROGRESS","bucket":"pending"},{"name":"e2e","state":"QUEUED","bucket":"pending"}]`, "", "test: IN_PROGRESS, e2e: QUEUED", ChecksPending},
		{"one failed, others pending", `[{"name":"test","state":"IN_PROGRESS","bucket":"pending"},{"name":"lint","state":"FAILURE","bucket":"fail"}]`, "", "lint: FAILURE", ChecksFailed},
		{"one cancelled", `[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"deploy","state":"CANCELLED","bucket":"cancel"}]`, "", "deploy: CANCELLED", ChecksFailed},
		{"a bucket gh does not name", `[{"name":"build","state":"STALE","bucket":"stale"}]`, "", "build: STALE", ChecksFailed},
		{"an empty list", `[]`, "", "", ChecksNone},
		{"none reported", "", "no checks reported on the 'feature' branch\n", "", ChecksNone},
		{"they cannot be read", "", "HTTP 502: Bad Gateway\nmore\n", "HTTP 502: Bad Gateway", ChecksUnread},
	} {
		bad, got := checksOf(c.stdout, c.stderr)
		if bad != c.bad || got != c.got {
			t.Errorf("%s: checksOf = %q, %d; want %q, %d", c.name, bad, got, c.bad, c.got)
		}
	}
}

// A commit has a workflow when .github/workflows holds a .yml or .yaml file, as the contents API names its files;
// none when it holds none, or when GitHub answers 404 (no such folder); unread on any other failure.
func TestWorkflowsOf(t *testing.T) {
	for _, c := range []struct {
		name    string
		res     proc.Result
		has, ok bool
	}{
		{"a .yml file", proc.Result{Stdout: "README.md\nci.yml\n"}, true, true},
		{"a .yaml file", proc.Result{Stdout: "release.yaml\n"}, true, true},
		{"files that are no workflow", proc.Result{Stdout: "README.md\nci.yml.off\n"}, false, true},
		{"an empty folder", proc.Result{}, false, true},
		{"no such folder", proc.Result{Code: 1, Stdout: `{"message":"Not Found","status":"404"}`, Stderr: "gh: Not Found (HTTP 404)\n"}, false, true},
		{"GitHub fails", proc.Result{Code: 1, Stderr: "gh: Bad Gateway (HTTP 502)\n"}, false, false},
		{"gh fails", proc.Result{Code: 1, Stderr: "error connecting to api.github.com\n"}, false, false},
	} {
		has, ok := workflowsOf(c.res)
		if has != c.has || ok != c.ok {
			t.Errorf("%s: workflowsOf = %v, %v; want %v, %v", c.name, has, ok, c.has, c.ok)
		}
	}
}

// A branch requires a check when a rule of its rulesets names one, as the rules API's answer lists their names; none
// when it names none, or when GitHub answers the 403 that asks for an upgrade (a private repository of a plan with no
// rulesets); unread on any other 403 and any other failure.
func TestRulesOf(t *testing.T) {
	const upgrade = "Upgrade to GitHub Pro or make this repository public to enable this feature."
	for _, c := range []struct {
		name         string
		res          proc.Result
		requires, ok bool
	}{
		{"a rule names a check", proc.Result{Stdout: "ci\n"}, true, true},
		{"no rule names a check", proc.Result{}, false, true},
		{"a plan with no rulesets", proc.Result{Code: 1, Stdout: `{"message":"` + upgrade + `","status":"403"}`, Stderr: "gh: " + upgrade + " (HTTP 403)\n"}, false, true},
		{"another 403", proc.Result{Code: 1, Stdout: `{"message":"Resource not accessible by integration","status":"403"}`, Stderr: "gh: Resource not accessible by integration (HTTP 403)\n"}, false, false},
		{"GitHub fails", proc.Result{Code: 1, Stderr: "gh: Bad Gateway (HTTP 502)\n"}, false, false},
		{"gh fails", proc.Result{Code: 1, Stderr: "error connecting to api.github.com\n"}, false, false},
	} {
		requires, ok := rulesOf(c.res)
		if requires != c.requires || ok != c.ok {
			t.Errorf("%s: rulesOf = %v, %v; want %v, %v", c.name, requires, ok, c.requires, c.ok)
		}
	}
}

// A pull request's issue, of those it closes: the session's own, else the one its branch is named after, else the
// first.
func TestClosedIssue(t *testing.T) {
	for _, c := range []struct {
		name   string
		closes []string
		branch string
		own    string
		want   string
	}{
		{"the session's own listed after another", []string{"90", "91"}, "fix", "91", "91"},
		{"the session's own before the branch's", []string{"90", "91"}, "90-flow", "91", "91"},
		{"the branch's, for a session with no issue", []string{"90", "91"}, "91-flow", "", "91"},
		{"the branch's, for a session whose issue it does not close", []string{"90", "91"}, "91-flow", "42", "91"},
		{"a branch named after an issue it does not close", []string{"90", "91"}, "9-flow", "", "90"},
		{"a branch named after none", []string{"90", "91"}, "91", "", "90"},
		{"none closed", nil, "91-flow", "91", ""},
	} {
		if got := ClosedIssue(c.closes, c.branch, c.own); got != c.want {
			t.Errorf("%s: ClosedIssue = %q, want %q", c.name, got, c.want)
		}
	}
}

// The agent list is read whole only when claude agents answers for both folders: one that fails lists nobody, and
// a session it does not list is then not known to have ended.
func TestListingRead(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for _, c := range []struct {
		name, script string
		jobs         int
		whole        bool
	}{
		{"both folders listed", "echo '[{\"id\":\"j1\",\"sessionId\":\"s1\"}]'", 2, true},
		{"none listed", "echo '[]'", 0, true},
		{"the second folder fails", "case \"$*\" in *worktrees*) exit 1;; esac; echo '[{\"id\":\"j1\"}]'", 1, false},
		{"claude fails", "exit 1", 0, false},
	} {
		if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"+c.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		r := &Repo{IO: run.IO{Cwd: bin}, Root: "/src/repo", Worktrees: "/src/repo.worktrees"}
		if got := len(r.Listing()); got != c.jobs || r.ListingRead() != c.whole {
			t.Errorf("%s: %d jobs, read whole %v; want %d, %v", c.name, got, r.ListingRead(), c.jobs, c.whole)
		}
	}
	r := &Repo{}
	r.SetListing(nil)
	if !r.ListingRead() {
		t.Error("a listing set is read whole")
	}
}
