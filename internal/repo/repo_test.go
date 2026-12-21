package repo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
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

// A URL on github.com, in each form OfURL reads, names a repository there; one on another host, or naming more
// than <owner>/<name>, does not, and its repository is asked of GitHub.
func TestOnGitHub(t *testing.T) {
	for url, want := range map[string]bool{
		"git@github.com:test/repo.git":           true,
		"git@github.com:test/repo":               true,
		"ssh://git@github.com/test/repo.git":     true,
		"ssh://git@github.com/test/repo":         true,
		"https://github.com/test/repo":           true,
		"https://github.com/test/repo.git":       true,
		"https://github.com/test/repo.git/":      true,
		"https://github.com/Test/Repo//":         true,
		"git@github.com:test/my.github.io.git":   true,
		"github-work:test/repo.git":              false,
		"git@github-work:test/repo.git":          false,
		"git@ghe.example.com:test/repo.git":      false,
		"https://ghe.example.com/test/repo.git":  false,
		"https://github.com.example.com/a/b.git": false,
		"https://github.com/test/repo/tree/main": false,
		"https://github.com/test":                false,
		"ssh://git@github.com:22/test/repo.git":  false,
		"/tmp/test/repo.git":                     false,
		"file:///tmp/test/repo.git":              false,
		"":                                       false,
	} {
		if got := OnGitHub(url); got != want {
			t.Errorf("OnGitHub(%q) = %v, want %v", url, got, want)
		}
	}
}

// GitHub's spelling of a repository is kept in one file per repository, whatever the case of the name asked.
func TestSpelled(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/state")
	for _, named := range []string{"test/repo", "Test/Repo", "TEST/REPO"} {
		if got := Spelled(named); got != "/state/team/repo-names/test_repo" {
			t.Errorf("Spelled(%q) = %q, want /state/team/repo-names/test_repo", named, got)
		}
	}
}

// git runs git with those arguments in dir, a committer named, and fails the test on an error.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if res := proc.Run(dir, "git", append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)...); !res.OK() {
		t.Fatalf("git %v: %s", args, res.Stderr)
	}
}

// The default branch is the one origin's HEAD names: none when the clone has no origin/HEAD, or one that names a
// branch git does not have.
func TestOriginHead(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "--bare", "-b", "trunk", "origin.git")
	git(t, dir, "clone", "-q", "origin.git", "empty")
	if got := OriginHead(filepath.Join(dir, "empty")); got != "" {
		t.Errorf("a clone of an empty repository: OriginHead = %q, want none", got)
	}
	git(t, filepath.Join(dir, "empty"), "commit", "-q", "--allow-empty", "-m", "init")
	git(t, filepath.Join(dir, "empty"), "push", "-q", "origin", "trunk")
	git(t, dir, "clone", "-q", "origin.git", "clone")
	clone := filepath.Join(dir, "clone")
	if got := OriginHead(clone); got != "trunk" {
		t.Errorf("a clone: OriginHead = %q, want trunk", got)
	}
	git(t, clone, "worktree", "add", "-q", "-b", "42-feature", filepath.Join(dir, "clone.worktrees", "42-feature"))
	if got := OriginHead(filepath.Join(dir, "clone.worktrees", "42-feature")); got != "trunk" {
		t.Errorf("a worktree of the clone: OriginHead = %q, want trunk", got)
	}
	git(t, clone, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/gone")
	if got := OriginHead(clone); got != "" {
		t.Errorf("origin/HEAD naming a branch git does not have: OriginHead = %q, want none", got)
	}
	git(t, clone, "remote", "set-head", "origin", "-d")
	if got := OriginHead(clone); got != "" {
		t.Errorf("no origin/HEAD: OriginHead = %q, want none", got)
	}
	if got := OriginHead(dir); got != "" {
		t.Errorf("no git repository: OriginHead = %q, want none", got)
	}
}

// fakeGH puts a gh first on PATH that logs each call in gh.log and answers gh repo view <owner>/<name> with
// GitHub's spelling, test/repo whatever the case asked, or fails as GitHub does with its GraphQL limit spent
// while the file limited is in its folder.
func fakeGH(t *testing.T) (bin string) {
	t.Helper()
	bin = t.TempDir()
	script := `#!/bin/sh
echo "$*" >>"` + bin + `/gh.log"
[ ! -f "` + bin + `/limited" ] || { echo "GraphQL: API rate limit already exceeded for user ID 1." >&2; exit 1; }
case "$1 $2 $(printf '%s' "$3" | tr '[:upper:]' '[:lower:]')" in
"repo view test/repo") echo test/repo ;;
*) echo "GraphQL: Could not resolve to a Repository with the name '$3'. (repository)" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return bin
}

// A URL on github.com names the repository: GitHub's spelling is asked once on the machine, then read from the
// state with no call, also by a clone whose URL is in another case and while GitHub's GraphQL limit is spent. A
// URL on another host asks GitHub each time, and with the limit spent stops, as one on github.com never resolved
// on the machine does.
func TestResolve(t *testing.T) {
	bin := fakeGH(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Cleanup(func() { gh.SetRepo("") })
	clone := t.TempDir()
	git(t, clone, "init", "-q", "-b", "main")
	// calls is the number of gh calls so far, one line each in gh.log.
	calls := func() int {
		b, _ := os.ReadFile(filepath.Join(bin, "gh.log")) // none yet reads as no call
		return strings.Count(string(b), "\n")
	}
	resolve := func(url string) (string, int, string) {
		t.Helper()
		git(t, clone, "remote", "remove", "origin")
		git(t, clone, "remote", "add", "origin", url)
		var errs strings.Builder
		before := calls()
		r, err := Resolve(run.IO{Cwd: clone, Out: &strings.Builder{}, Err: &errs}, "team test")
		full := ""
		if err == nil {
			full = r.Full
		}
		return full, calls() - before, errs.String()
	}
	git(t, clone, "remote", "add", "origin", "/elsewhere")
	for _, c := range []struct {
		name, url, want string
		calls           int
		limited         bool
	}{
		{"a URL on another host asks GitHub", "git@github-work:Test/Repo.git", "test/repo", 1, false},
		{"and asks again each time", "git@github-work:Test/Repo.git", "test/repo", 1, false},
		{"a URL on github.com never resolved, the limit spent, stops", "git@github.com:test/repo.git", "", 1, true},
		{"a URL on github.com asks GitHub the first time", "git@github.com:Test/Repo.git", "test/repo", 1, false},
		{"then reads its spelling with no call", "https://github.com/test/repo", "test/repo", 0, false},
		{"another case, with the limit spent", "ssh://git@github.com/TEST/repo.git/", "test/repo", 0, true},
		{"a URL on another host, with the limit spent, stops", "git@github-work:test/repo.git", "", 1, true},
		{"a repository GitHub does not know stops", "git@github.com:test/other.git", "", 1, false},
	} {
		if c.limited {
			if err := os.WriteFile(filepath.Join(bin, "limited"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		} else {
			_ = os.Remove(filepath.Join(bin, "limited"))
		}
		full, n, errs := resolve(c.url)
		if full != c.want || n != c.calls {
			t.Errorf("%s: resolved %q with %d calls to GitHub, want %q with %d (%s)", c.name, full, n, c.want, c.calls, errs)
		}
		if c.want == "" && !strings.HasSuffix(errs, "team test: the GitHub repository of "+clone+" cannot be resolved (gh repo view failed): stopped before reading or writing any state\n") {
			t.Errorf("%s: says %q, want that it stopped", c.name, errs)
		}
	}
	if got := fsx.Read(Spelled("test/other")); got != "" {
		t.Errorf("a repository GitHub does not know keeps %q, want nothing", got)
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
