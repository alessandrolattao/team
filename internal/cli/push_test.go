package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// What git merge-tree --write-tree --name-only -z --no-messages prints: the tree, then the files that conflict,
// each ended by a NUL, unquoted.
func TestParseMergeTree(t *testing.T) {
	cases := []struct {
		name, out, tree string
		files           []string
	}{
		{"clean", "5b4bf90\x00", "5b4bf90", nil},
		{"conflicts, a name with a space among them", "0375d6b\x00a\x00sp ace\x00", "0375d6b", []string{"a", "sp ace"}},
		{"nothing printed", "", "", nil},
	}
	for _, c := range cases {
		tree, files := parseMergeTree(c.out)
		if tree != c.tree || !slices.Equal(files, c.files) {
			t.Errorf("%s: got %q %q, want %q %q", c.name, tree, files, c.tree, c.files)
		}
	}
}

// The landing commit's message: the subject, then after a blank line the whole message of each commit the landing
// brings, as git log -z --format=%B prints them (each ended by a NUL), a blank line between them, their trailing
// blank lines dropped; the subject alone when the branch has none but merges.
func TestLandingMessage(t *testing.T) {
	cases := []struct{ name, log, want string }{
		{"subjects and bodies, oldest first", "first\n\nwhy first\nmore\n\x00second only\n\x00third\n\nwhy third\n\nand then\n\x00",
			"Title (#4)\n\nfirst\n\nwhy first\nmore\n\nsecond only\n\nthird\n\nwhy third\n\nand then\n"},
		{"trailing blank lines", "first\n\n\n\x00", "Title (#4)\n\nfirst\n"},
		{"none but merges", "", "Title (#4)\n"},
	}
	for _, c := range cases {
		if got := landingMessage("Title (#4)", c.log); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// On a conflict: merge the default branch in, push the branch plainly; the code review and the QA of the new head
// only for an issue that carries them.
func TestMergeYourself(t *testing.T) {
	if got, want := mergeYourself("origin", "main", "4-x", "4", false), "Merge origin/main into your branch (git merge origin/main), resolve the conflicts, test, push your branch (git push origin 4-x), then team push 4 again"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := mergeYourself("origin", "main", "4-x", "4", true); !strings.Contains(got, "(git push origin 4-x), get the code review and the QA of its new head, where the issue carries them, then team push 4 again") {
		t.Errorf("gated: got %q", got)
	}
}

// git merge-tree exits 1 for a conflict and for a commit it cannot read alike: only the tree printed tells them
// apart.
func TestMergeTree(t *testing.T) {
	dir := t.TempDir()
	sh := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(msg string) {
		t.Helper()
		sh("add", ".")
		sh("-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", msg)
	}
	sh("init", "-q", "-b", "main")
	write("a", "1\n")
	write("b", "1\n")
	commit("base")
	sh("checkout", "-q", "-b", "work")
	write("a", "work\n")
	commit("work")
	sh("checkout", "-q", "main")
	write("b", "main\n")
	commit("main")

	tree, clean, files, said := mergeTree(dir, "work", "main")
	if tree == "" || !clean || files != nil || said != "" {
		t.Fatalf("clean merge: got %q %v %q %q", tree, clean, files, said)
	}
	if got := sh("cat-file", "-p", tree+":a") + " " + sh("cat-file", "-p", tree+":b"); got != "work main" {
		t.Errorf("the merged tree holds both sides: got %q", got)
	}

	write("a", "main\n")
	commit("main again")
	tree, clean, files, said = mergeTree(dir, "work", "main")
	if tree == "" || clean || !slices.Equal(files, []string{"a"}) || said != "" {
		t.Errorf("conflict: got %q %v %q %q", tree, clean, files, said)
	}

	tree, clean, files, said = mergeTree(dir, "work", "nosuch")
	if tree != "" || clean || files != nil || !strings.Contains(said, "nosuch") {
		t.Errorf("no such commit: got %q %v %q %q", tree, clean, files, said)
	}
}

// The branch's latest merge of a landing commit, where the commits a landing lists start: a merge whose tree is the
// tree of its other parent, that parent on the default branch's first-parent history; none for a merge of the
// default branch into a branch that holds more than it, nor for a merge of a commit off that history.
func TestLastLandingMerge(t *testing.T) {
	dir := t.TempDir()
	sh := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(file, msg string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(msg+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sh("add", file)
		sh("commit", "-q", "-m", msg)
	}
	// land: the commit team push makes of the branch on main, main moved to it.
	land := func() string {
		t.Helper()
		tree, clean, _, said := mergeTree(dir, "work", "main")
		if !clean {
			t.Fatalf("landing: %q", said)
		}
		landed := sh("commit-tree", tree, "-p", "main", "-m", "landed")
		sh("update-ref", "refs/heads/main", landed)
		return landed
	}
	onMain := func(file string) {
		t.Helper()
		sh("checkout", "-q", "main")
		commit(file, file)
		sh("checkout", "-q", "work")
	}
	sh("init", "-q", "-b", "main")
	commit("base", "base")
	sh("checkout", "-q", "-b", "work")
	commit("a", "A")
	onMain("x")
	sh("merge", "-q", "--no-edit", "main")
	commit("b", "B")
	if got := lastLandingMerge(dir, "main", "work"); got != "" {
		t.Errorf("never landed, main merged into the branch's work: got %q, want none", got)
	}

	landed := land()
	sh("merge", "-q", "--no-edit", landed)
	took := sh("rev-parse", "HEAD")
	commit("f", "F")
	if got := lastLandingMerge(dir, "main", "work"); got != took {
		t.Errorf("landed, the landing merged in, then a follow-up: got %q, want the merge %q", got, took)
	}
	onMain("y")
	sh("merge", "-q", "--no-edit", "main")
	if got := lastLandingMerge(dir, "main", "work"); got != took {
		t.Errorf("main merged in again, the branch holding more: got %q, want the merge of the landing %q", got, took)
	}
	if got := sh("log", "--no-merges", "--reverse", "--format=%s", "main..work", "^"+took); got != "F" {
		t.Errorf("listed from there: got %q, want F", got)
	}

	// A commit of a side branch merged into main, off main's first-parent history, with the branch's tree, merged
	// into the branch: not a landing.
	side := sh("commit-tree", "work^{tree}", "-p", "main", "-m", "side")
	sh("checkout", "-q", "main")
	sh("merge", "-q", "--no-ff", "--no-edit", side)
	sh("checkout", "-q", "work")
	sh("merge", "-q", "--no-ff", "--no-edit", side)
	if got := sh("rev-parse", "HEAD^{tree}"); got != sh("rev-parse", side+"^{tree}") {
		t.Fatalf("the merge of the side commit: tree %q, want its own", got)
	}
	if got := lastLandingMerge(dir, "main", "work"); got != took {
		t.Errorf("a commit off main's first-parent history merged in: got %q, want the merge of the landing %q", got, took)
	}

	landed = land()
	sh("merge", "-q", "--no-edit", landed)
	again := sh("rev-parse", "HEAD")
	if got := lastLandingMerge(dir, "main", "work"); got != again {
		t.Errorf("landed again: got %q, want the latest merge of a landing %q", got, again)
	}
}
