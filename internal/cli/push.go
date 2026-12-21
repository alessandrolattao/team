package cli

import (
	"bytes"
	stdio "io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/gh"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// quiet is the command's error output thrown away, as `2>/dev/null`, with its standard output captured in out
// (thrown away too when nil).
func quiet(io run.IO, out stdio.Writer) run.IO {
	if out == nil {
		out = stdio.Discard
	}
	return run.IO{Cwd: io.Cwd, In: strings.NewReader(""), Out: out, Err: stdio.Discard, Ctx: io.Ctx}
}

// muted is the command's standard output thrown away, as `>/dev/null`, its error output kept.
func muted(io run.IO) run.IO {
	io.Out = stdio.Discard
	io.In = strings.NewReader("")
	return io
}

// answer is what a command run in-process printed, its trailing newlines removed, whatever its status.
func answer(io run.IO, f fn, args ...string) string {
	var b bytes.Buffer
	_ = f(quiet(io, &b), args) // a failure leaves an answer that is none of those expected
	return strings.TrimRight(b.String(), "\n")
}

// git runs git in the command's folder, its output and error output the command's own.
func git(io run.IO, args ...string) bool {
	return proc.Cmd{Dir: io.Cwd, Stdout: io.Out, Stderr: io.Err}.Run("git", args...).OK()
}

// gitOut is git's output in the command's folder, its error output the command's own.
func gitOut(io run.IO, args ...string) string {
	return proc.Cmd{Dir: io.Cwd, Stderr: io.Err}.Run("git", args...).Out()
}

// gitSaid is git's output and error output together, as $(git ... 2>&1), and whether it succeeded.
func gitSaid(io run.IO, args ...string) (string, bool) {
	var b bytes.Buffer
	res := proc.Cmd{Dir: io.Cwd, Stdout: &b, Stderr: &b}.Run("git", args...)
	return strings.TrimRight(b.String(), "\n"), res.OK()
}

var isoTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`)

// checkPasses refuses the head unless
//   - the code review passed it, when the issue carries the label review (team review): without it, the work
//     goes with no code review;
//   - the QA passed it, when the issue carries the label qa (team qa);
//   - neither was recorded before the issue's latest `## Technical decisions` comment written by the team's
//     account, the one the issues are assigned to (read only for an issue with one of the two labels): one by any
//     other author counts as none.
//
// The review and QA records are keyed by the issue, with the pushed head of its branch they are about. refuse
// says why and ends the command. It tells whether the issue carries either label: a new head of its branch needs
// its code review or its QA.
func checkPasses(io run.IO, r *repo.Repo, issue, head string, refuse func(string) error) (bool, error) {
	reviewNeeded := answer(io, review, "needed", issue)
	switch reviewNeeded {
	case "yes":
		if field(r.Path("review", issue), 1) != head {
			return false, refuse("issue #" + issue + " carries the label review and the code review has not passed the current head: push it, then team review request " + issue)
		}
	case "no":
	default:
		return false, refuse("could not read the labels of #" + issue + ": try again")
	}
	qaNeeded := answer(io, qa, "needed", issue)
	if qaNeeded != "yes" && qaNeeded != "no" {
		return false, refuse("could not read the labels of #" + issue + ": try again")
	}
	// A review or a QA pass recorded before the issue's latest `## Technical decisions`, written by the team's
	// account, checked older decisions. An issue with neither a code review nor a QA has nothing to check against
	// them: its comments are not read.
	decided := ""
	if reviewNeeded == "yes" || qaNeeded == "yes" {
		user := gh.Run(io.Cwd, "api", "user", "--jq", ".login")
		if !user.OK() {
			return false, refuse("could not read the team's GitHub account: try again")
		}
		res := decisions(io.Cwd, r.Full, issue, user.Out())
		if !res.OK() {
			return false, refuse("could not read the comments of #" + issue + ": try again")
		}
		decided = res.Out()
	}
	// before tells whether the latest decisions are newer than the recorded time. The times are UTC in GitHub's
	// own format, so they compare as text; a record of an older version, with no time, is older than any.
	before := func(at string) bool {
		if decided == "" {
			return false
		}
		if !isoTime.MatchString(at) {
			return true
		}
		return decided > at
	}
	if reviewNeeded == "yes" && before(field(r.Path("review", issue), 2)) {
		return false, refuse("the decisions changed after the code review: team review request " + issue)
	}
	if qaNeeded == "yes" {
		rec := r.Path("qa", issue)
		if field(rec, 1) != "pass" || field(rec, 2) != head {
			return false, refuse("issue #" + issue + " carries the label qa and the QA has not passed this head: team qa request " + issue)
		}
		if before(field(rec, 3)) {
			return false, refuse("the decisions changed after the QA: team qa request " + issue)
		}
	}
	return reviewNeeded == "yes" || qaNeeded == "yes", nil
}

// replaceFirstLine changes the first line of the file, when it starts with prefix, to start with with.
func replaceFirstLine(path, prefix, with string) {
	b, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(b, []byte(prefix)) {
		return
	}
	_ = os.WriteFile(path, append([]byte(with), b[len(prefix):]...), 0o644) // as sed -i left it when it failed: as it was
}

// mergeYourself is how the developer goes on when the merge of its branch with the default branch conflicts: it
// merges <remote>/<base> into its branch itself, resolves the conflicts, tests, and pushes its branch with a plain
// git push: an issue's branch is never rewritten. Its new head needs its code review and its QA, where the issue
// carries them (gated). Then team push again.
func mergeYourself(remote, base, branch, issue string, gated bool) string {
	steps := []string{
		"Merge " + remote + "/" + base + " into your branch (git merge " + remote + "/" + base + ")",
		"resolve the conflicts",
		"test",
		"push your branch (git push " + remote + " " + branch + ")",
	}
	if gated {
		steps = append(steps, "get the code review and the QA of its new head, where the issue carries them")
	}
	return strings.Join(steps, ", ") + ", then team push " + issue + " again"
}

// parseMergeTree reads what git merge-tree --write-tree --name-only -z --no-messages printed: the tree of the
// merge, then the files that conflict, each ended by a NUL.
func parseMergeTree(out string) (tree string, files []string) {
	parts := strings.Split(out, "\x00")
	for _, p := range parts[1:] {
		if p != "" {
			files = append(files, p)
		}
	}
	return strings.TrimSpace(parts[0]), files
}

// mergeTree merges the commits ours and theirs as git merge would, reading and writing neither the worktree nor
// the index (git merge-tree --write-tree): the tree of the merge, and whether it is clean; when it is not, the
// files that conflict (none for a conflict of no single file, such as some directory renames). With no tree, git
// could not merge them at all, and said is its error output: it exits 1 for that too, printing no tree.
func mergeTree(cwd, ours, theirs string) (tree string, clean bool, files []string, said string) {
	res := proc.Run(cwd, "git", "merge-tree", "--write-tree", "--name-only", "-z", "--no-messages", ours, theirs)
	tree, files = parseMergeTree(res.Stdout)
	if tree == "" || (res.Code != 0 && res.Code != 1) {
		return "", false, nil, strings.TrimRight(res.Stderr, "\n")
	}
	return tree, res.Code == 0, files, ""
}

// lastLandingMerge is the branch's latest merge of a landing commit, among its merges the default branch lacks
// (onto..head, descendants first): a merge whose tree is the tree of one of its other parents, that parent a commit
// of onto's first-parent history. It is the merge team push makes right after a landing (takeLanding): the commit
// landed held all the branch had, so the merge changes nothing on its side. A merge of the default branch into a
// branch that holds nothing more counts as well: the commits before it bring nothing either. None: "".
func lastLandingMerge(cwd, onto, head string) string {
	var trunk map[string]bool
	for line := range strings.SplitSeq(proc.Run(cwd, "git", "log", "--merges", "--topo-order", "--format=%H %T %P", onto+".."+head).Out(), "\n") {
		ids := strings.Fields(line)
		if len(ids) < 4 {
			continue
		}
		args := []string{"rev-parse"}
		for _, other := range ids[3:] {
			args = append(args, other+"^{tree}")
		}
		trees := strings.Fields(proc.Run(cwd, "git", args...).Out())
		for i, other := range ids[3:] {
			if i >= len(trees) || trees[i] != ids[1] {
				continue
			}
			if trunk == nil {
				trunk = map[string]bool{}
				for c := range strings.SplitSeq(proc.Run(cwd, "git", "rev-list", "--first-parent", onto).Out(), "\n") {
					trunk[c] = true
				}
			}
			if trunk[other] {
				return ids[0]
			}
		}
	}
	return ""
}

// landingMessage is the message of the commit team push lands: the subject, then, after a blank line, the whole
// message (subject and body) of each commit the landing brings, oldest first, a blank line between them, as
// git merge --squash prepares its message without its header and commit ids. log is what
// git log --no-merges --reverse -z --format=%B printed: each message ended by a NUL.
func landingMessage(subject, log string) string {
	var msgs []string
	for m := range strings.SplitSeq(log, "\x00") {
		if m = strings.TrimSpace(m); m != "" {
			msgs = append(msgs, m)
		}
	}
	if len(msgs) == 0 {
		return subject + "\n"
	}
	return subject + "\n\n" + strings.Join(msgs, "\n\n") + "\n"
}

// push pushes the developer's issue's work to the default branch, from its worktree, once everything holds for
// its current head (the worktree's HEAD): the code review and the QA its labels ask for passed it, neither
// recorded before the issue's latest `## Technical decisions` (checkPasses). An issue with the label pr is
// refused: it reaches the default branch through its pull request (team merge). So is a session with comments
// written to it that it has not read yet, before anything (stopOnUnread): it reads them in the output, and runs
// team push again if the push still stands.
// It lands the branch as one commit on top of the default branch, never rewriting the branch nor touching the
// worktree to merge: it fetches the default branch, merges the head with <remote>/<base> as git merge would
// (git merge-tree --write-tree), and makes one commit of that tree whose parent is <remote>/<base> (git
// commit-tree, signed where the account's git signs commits, commit.gpgSign). Nothing the branch holds is
// dropped, its merge commits included:
//   - a merge with no conflict is pushed to the default branch, a fast-forward that goes through the repository's
//     pre-push hook, with the worktree checked out on the commit, detached, for that push alone (deliver): a hook
//     that reads the checkout reads what is pushed, with the worktree's dependencies; then the branch again,
//     pushed or not. The passes of the head go with the commit pushed;
//   - a worktree a team push cut off left on its commit, detached, goes back to its branch first, and it says so
//     (landingMark);
//   - a merge with a conflict pushes nothing, and it stops: the developer merges <remote>/<base> into its branch,
//     resolves, tests and pushes its branch with a plain git push, which gives a new head that needs its code
//     review and its QA where the issue carries them (mergeYourself);
//   - a default branch that holds already everything the branch changes (the merge's tree is its own) has nothing
//     to push: said before the passes are checked, since they went with the commit pushed;
//   - a push refused because the default branch moved is fetched, merged and pushed again; any other refusal
//     (the pre-push hook, a rule of the remote) stops it, with git's own words;
//   - once the default branch took the commit, and its tag when there is one, the developer's branch takes that
//     commit in with a merge (takeLanding), so a follow-up commit on it lands with no conflict on the files it
//     landed; a merge that fails is undone and said, the landing standing;
//   - once pushed, it deletes the issue's branch on the remote, through GitHub's API: the pre-push hook runs
//     once (repo.DeleteBranch). When the deletion fails, one line says the work is on the default branch at
//     the commit pushed, and how to delete the branch.
//
// The commit's message: the subject `<issue title> (#<issue>)`, or --message's, then the whole message (subject and
// body) of each commit the landing brings, oldest first, a blank line between them, as git merge --squash prepares
// its message without its header and commit ids (landingMessage): the branch's commits other than merges made since
// its latest merge of a landing commit (lastLandingMerge), or since it was cut when it has none, so a follow-up
// landing lists the follow-up only, never again what an earlier landing listed. No closing keyword: the issue is
// closed once its run is green.
// A red default branch stops nobody: it is red for many reasons, most of them someone else's.
// The session's status keeps the commit pushed and when (pushed, pushed_at): team done tells the tech lead, the
// developer's pane shows it, team main-ci starts its 5 minutes from it. Its stage is pushing once the passes are
// checked, CI once pushed.
// Then run team main-ci <sha> --wait in the background: it follows the runs of the pushed commit.
//
//	team push <issue> [--tag <name>] [--message <subject>]
//	--tag <name>         tags the commit it pushes <name> (a release's v<version>, when the repository's
//	                     instructions ask for one), and pushes the tag only once the default branch took the
//	                     commit: a tag pushed with a push the remote refuses would start the tag's runs all the
//	                     same. The tag is annotated, its message its name, and signed where the account's git
//	                     signs tags (tag.gpgSign): no editor opens. A tag that exists already, here or on the
//	                     remote, refuses the push; one that cannot be made or pushed leaves the push, says so,
//	                     with how to push it, and exits 1.
//	--message <subject>  the commit's subject in place of `<issue title> (#<issue>)`, when the repository's
//	                     instructions ask a format for commit messages. It replaces the subject only: the
//	                     messages of the commits the landing brings follow it all the same.
func push(io run.IO, args []string) error {
	const prog = "team push"
	issue, err := need(io, prog, args, 0, "issue number")
	if err != nil {
		return err
	}
	tag, subject := "", ""
	for rest := args[1:]; len(rest) > 0; rest = rest[2:] {
		var v string
		switch rest[0] {
		case "--tag":
			if v, err = need(io, prog, rest, 1, "name of the tag"); err != nil {
				return err
			}
			tag = v
		case "--message":
			if v, err = need(io, prog, rest, 1, "subject of the commit"); err != nil {
				return err
			}
			subject = v
		default:
			return io.Fail(2, "unknown option '"+rest[0]+"'")
		}
	}
	me := session()
	if err := stopOnUnread(io, me, "NOT PUSHED", prog+" "+strings.Join(args, " ")); err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	refuse := func(why string) error { return io.Fail(1, "NOT PUSHED: "+why) }

	// A team push cut off while the worktree was on the commit it pushed left it there, detached, with its mark:
	// back on its branch first. A mark the worktree has moved away from is stale.
	mark := landingMark(io)
	if was, landed, ok := strings.Cut(fsx.Line(mark, 1), "\t"); ok {
		if gitOut(io, "rev-parse", "--abbrev-ref", "HEAD") == "HEAD" && gitOut(io, "rev-parse", "HEAD") == landed {
			if said, ok := gitSaid(io, "checkout", "-q", was); !ok {
				return refuse("the worktree is on " + run.Short(landed) + ", the commit of a team push cut off, and " + was + " could not be checked out again: " + said)
			}
			io.Println("the worktree was on " + run.Short(landed) + ", the commit of a team push cut off: back on " + was)
		}
		_ = os.Remove(mark) // a mark left over is stale, and read as such
	}

	remote := r.Remote()
	base := r.BaseBranch()
	res := proc.Cmd{Dir: io.Cwd, Stderr: io.Err}.Run("git", "rev-parse", "--abbrev-ref", "HEAD")
	if !res.OK() {
		return run.Exit(res.Code)
	}
	branch := res.Out()
	switch branch {
	case "HEAD":
		return refuse("no branch is checked out here: run it in your worktree, on your issue's branch")
	case base:
		return refuse("this is " + base + ": run it in your worktree, on your issue's branch")
	}
	if dirty := gitOut(io, "status", "--porcelain", "--untracked-files=no"); dirty != "" {
		return refuse(branch + " has uncommitted changes: commit them, or drop them, first")
	}
	res = proc.Cmd{Dir: io.Cwd, Stderr: io.Err}.Run("git", "rev-parse", "HEAD")
	if !res.OK() {
		return run.Exit(res.Code)
	}
	head := res.Out()

	switch issueMode(io.Cwd, issue).Out() {
	case "trunk":
	case "pr":
		return refuse("issue #" + issue + " carries the label pr: it reaches " + base + " through its pull request (team merge <pr>)")
	default:
		return refuse("could not read the labels of #" + issue + ": try again")
	}

	// fetch: the default branch as the remote has it now, and the commit it is at.
	fetch := func() (string, error) {
		if !git(io, "fetch", "-q", remote, base) {
			return "", refuse("could not fetch " + base + " from " + remote + ": try again")
		}
		return gitOut(io, "rev-parse", remote+"/"+base), nil
	}
	// merged: the tree of the head merged with onto, when it is clean and changes onto; a conflict, a merge git
	// cannot make or nothing to push stop.
	merged := func(onto string, gated bool) (string, error) {
		tree, clean, files, said := mergeTree(io.Cwd, head, onto)
		switch {
		case tree == "":
			return "", refuse("the merge of " + branch + " with " + remote + "/" + base + " failed: " + said)
		case !clean:
			which := ""
			if len(files) > 0 {
				which = " (" + strings.Join(files, ", ") + ")"
			}
			return "", refuse(branch + " conflicts with " + base + which + ": nothing is pushed. " + mergeYourself(remote, base, branch, issue, gated))
		case tree == gitOut(io, "rev-parse", onto+"^{tree}"):
			return "", refuse("nothing to push: " + base + " holds already everything " + branch + " changes")
		}
		return tree, nil
	}

	onto, err := fetch()
	if err != nil {
		return err
	}
	// Pushed already, its passes gone with the commit pushed: nothing to push, before they are checked.
	if tree, clean, _, _ := mergeTree(io.Cwd, head, onto); clean && tree == gitOut(io, "rev-parse", onto+"^{tree}") {
		return refuse("nothing to push: " + base + " holds already everything " + branch + " changes")
	}
	gated, err := checkPasses(io, r, issue, head, refuse)
	if err != nil {
		return err
	}
	if tag != "" {
		there := proc.Run(io.Cwd, "git", "ls-remote", remote, "refs/tags/"+tag).Out()
		if there+gitOut(io, "tag", "-l", tag) != "" {
			return refuse("the tag " + tag + " exists already")
		}
	}
	if subject == "" {
		title := titleOf(io.Cwd, issue)
		if title == "" {
			return refuse("could not read the title of #" + issue + ": try again")
		}
		subject = title + " (#" + issue + ")"
	}
	sign := proc.Run(io.Cwd, "git", "config", "--type=bool", "commit.gpgSign").Out() == "true"
	state.SetStage(me, "pushing")

	var pushed string
	for {
		tree, err := merged(onto, gated)
		if err != nil {
			return err
		}
		// What the landing brings: the branch's commits since its latest merge of a landing commit, or since it was
		// cut; the commits of the default branch it merged after that left out.
		brings := []string{"log", "--no-merges", "--reverse", "-z", "--format=%B", onto + ".." + head}
		if took := lastLandingMerge(io.Cwd, onto, head); took != "" {
			brings = append(brings, "^"+took)
		}
		log := gitOut(io, brings...)
		made := []string{"commit-tree", tree, "-p", onto}
		if sign {
			made = append(made, "-S")
		}
		res := proc.Cmd{Dir: io.Cwd, Stdin: strings.NewReader(landingMessage(subject, log))}.Run("git", append(made, "-F", "-")...)
		if !res.OK() {
			return refuse("could not make the commit of " + branch + " on " + remote + "/" + base + ": " + strings.TrimRight(res.Stderr, "\n"))
		}
		pushed = res.Out()
		took, err := deliver(io, mark, remote, base, branch, pushed, refuse)
		if err != nil {
			return err
		}
		if took {
			break
		}
		// Refused: when the default branch moved, merged with it again and pushed again; for anything else git
		// said why.
		if !git(io, "fetch", "-q", remote, base) {
			return refuse("the push to " + base + " was refused, and " + base + " could not be fetched: try again")
		}
		moved := gitOut(io, "rev-parse", remote+"/"+base)
		if moved == onto {
			return refuse("the push to " + base + " was refused: git says why above")
		}
		onto = moved
		io.Println(base + " moved: " + branch + " landed on it again, and pushed again")
	}
	// The passes of the head go with the commit pushed, with their time and summary.
	if rec := r.Path("review", issue); field(rec, 1) == head {
		replaceFirstLine(rec, head+"\t", pushed+"\t")
	}
	if rec := r.Path("qa", issue); field(rec, 1) == "pass" && field(rec, 2) == head {
		replaceFirstLine(rec, "pass\t"+head+"\t", "pass\t"+pushed+"\t")
	}
	at := state.Now()
	if me != "" {
		state.StatusSet(me, func(o *ojson.Object) {
			o.Set("pushed", pushed)
			o.Set("pushed_at", state.Num(at))
			o.Del("merged")
			o.Set("stage", "CI")
		})
		state.Set(me, "working", "pushed "+run.Short(pushed)+" to "+base+", waits for its run")
	}
	io.Println("pushed " + run.Short(pushed) + " to " + base)
	code := 0
	if tag != "" {
		short := run.Short(pushed)
		switch {
		case !git(io, "tag", "-m", tag, tag, pushed):
			io.Errln("pushed " + short + " to " + base + ", but it is not tagged " + tag + ": git says why above; tag it with git tag -m " + tag + " " + tag + " " + pushed + ", then push the tag with git push " + remote + " refs/tags/" + tag)
			code = 1
		case git(io, "push", "-q", remote, "refs/tags/"+tag):
			io.Println("tagged " + short + " " + tag + " on " + remote)
		default:
			io.Errln("pushed " + short + " to " + base + ", but its tag " + tag + " is not pushed: git says why above; push it with git push " + remote + " refs/tags/" + tag)
			code = 1
		}
	}
	takeLanding(io, base, branch, pushed)
	r.DeleteBranch(remote, branch, pushed, base)
	io.Println("next: team main-ci " + pushed + " --wait, in the background")
	return run.Status(code)
}

// takeLanding merges the commit team push landed into the developer's branch (git merge --no-edit), once the
// default branch took it: that commit holds everything the branch has, so the merge is clean, and the branch's
// merge base with the default branch is then that commit, so a follow-up commit on the branch (a fix after a red
// run, a step left for later) lands with no conflict on the files the branch landed, where its old merge base, the
// commit it was cut from, would meet the default branch's copy of the same change. A merge that fails is undone
// (git merge --abort, which finds nothing to undo when the merge never started) and said, with git's words and
// the command that makes it; so is a worktree left off the branch (deliver): the landing stands either way.
func takeLanding(io run.IO, base, branch, landed string) {
	why := "pushed " + run.Short(landed) + " to " + base + ", but " + branch + " has not taken it in: "
	how := "merge it with git merge --no-edit " + landed + ", so a follow-up commit lands with no conflict"
	if gitOut(io, "rev-parse", "--abbrev-ref", "HEAD") != branch {
		io.Errln(why + "the worktree is not on it; once back on it, " + how)
		return
	}
	said, ok := gitSaid(io, "merge", "--no-edit", landed)
	if ok {
		return
	}
	proc.Run(io.Cwd, "git", "merge", "--abort")
	if said != "" {
		io.Errln(said)
	}
	io.Errln(why + "git says why above; " + how)
}

// awaitChecks looks at a pull request's checks (look: repo.ChecksNotGreen) every 10 seconds (MERGE_CHECKS_LOOK)
// while they say nothing yet: with none reported, for up to start minutes from its first look, for them to
// start; while some are pending and none failed, for up to pending minutes from the first look that saw them
// pending, for them to end. Each wait is said once, and so is a wait for checks to start that ends with none.
// None can come (cannot, asked once, at the first look that sees none: no workflow at the pull request's head and
// no check its base branch requires): it says so and waits for none. It returns its last answer.
func awaitChecks(io run.IO, pr string, start, pending int, look func() (string, int), cannot func() bool) (string, int) {
	startEnd := state.Now() + int64(start)*60
	var pendingEnd int64
	toldNone, seenPending := false, false
	for {
		bad, got := look()
		switch got {
		case repo.ChecksNone:
			if !toldNone && cannot() {
				io.Println("no workflow and no required check on #" + pr + ": no checks to wait for")
				return bad, got
			}
			if state.Now() >= startEnd {
				io.Println("no check started on #" + pr + " in " + strconv.Itoa(start) + " minutes: it has none")
				return bad, got
			}
			if !toldNone {
				io.Println("no checks reported on #" + pr + " yet: waiting for them to start, up to " + strconv.Itoa(start) + " minutes")
				toldNone = true
			}
		case repo.ChecksPending:
			if !seenPending {
				seenPending = true
				pendingEnd = state.Now() + int64(pending)*60
				if state.Now() < pendingEnd {
					io.Println("checks of #" + pr + " still pending: waiting for them to end, up to " + strconv.Itoa(pending) + " minutes")
				}
			}
			if state.Now() >= pendingEnd {
				return bad, got
			}
		default:
			return bad, got
		}
		_ = clock.Sleep(io.Context(), envSeconds("MERGE_CHECKS_LOOK", 10)) // as sleep 10 || true
	}
}

// merge merges the pull request of the developer's issue, one that carries the label pr, once everything holds
// for its current head:
//   - the code review and the QA its issue's labels ask for passed it, neither recorded before the issue's
//     latest `## Technical decisions` (checkPasses);
//   - every check of the pull request is green: passed or skipped, as gh pr checks --json name,state,bucket
//     says by its bucket (pass, skipping). Checks take a moment to start: with none reported yet it waits for
//     them, looking again every 10 seconds (MERGE_CHECKS_LOOK, in seconds) for up to 5 minutes
//     (MERGE_CHECKS_WAIT, in minutes), and only a pull request on which no check starts by then counts as
//     having none, so a merge in its first seconds never skips them. It does not wait for checks that cannot
//     come: at the first look that sees none, a head with no workflow file (repo.HasWorkflow) and a base
//     branch that requires no status check (repo.RequiresChecks) merge at once; either unread, it waits. A
//     check that has not ended has not failed: while some are pending and none failed, it waits for them to
//     end, looking again every 10 seconds for up to 60 minutes (MERGE_CHECKS_PENDING, in minutes), and refuses
//     naming those still pending by then. One that failed or was cancelled (fail, cancel) refuses at once,
//     naming it, whatever the others do.
//
// Of the issues the pull request closes, the one checked is the session's own, else the one its branch is named
// after, else the first (repo.ClosedIssue); the session's own too when it closes none. The others are closed by
// GitHub's merge and are not checked.
//
// An issue without the label pr is refused: it is pushed to the default branch (team push). So is a session with
// comments written to it that it has not read yet, before anything (stopOnUnread): it reads them in the output,
// and runs team merge again if the merge still stands.
// The method is the one the repository's own instructions ask for (--rebase, --squash); without one, a merge
// commit when the repository allows it, else the method it allows.
// When gh pr merge fails, the merge may have landed all the same (GitHub failing to answer during an incident):
// its merge commit says so (repo.MergeCommitOf), and it goes on as after a merge. With none, GitHub refused it:
// when the pull request has review threads that are not resolved (repo.OpenThreads), as a ruleset that asks for
// their resolution refuses, it refuses naming them, how many and the link of each one's first comment, one per
// line; otherwise it fails, with gh's error. Once merged, the pull request's branch is deleted on the remote,
// through GitHub's API (repo.DeleteBranch), only when the pull request comes from this repository
// (isCrossRepository false): a fork's branch is the fork's, and a branch of ours with its name is not the one
// merged. When the deletion fails, one line says the work is on the branch it merged into at the merge commit,
// and how to delete the branch.
// The session's status keeps the pull request merged: team done tells the tech lead, team main-ci says how its
// run went. Its stage is pushing while it waits for the checks and merges, CI once merged. Then run team main-ci <pr> --wait in the background: it follows the CI and deploy of the merge
// commit.
//
//	team merge <pr> [--merge|--rebase|--squash] [--tag <name>]
//	--tag <name>   tags the merge commit <name> right after the merge (a release's v<version>, when the
//	               repository's instructions ask for one) and pushes the tag, through the repository's pre-push
//	               hook. The tag is annotated, its message its name, and signed where the account's git signs
//	               tags. One that exists already refuses the merge; one that cannot be pushed leaves the merge,
//	               and says how to push it.
func merge(io run.IO, args []string) error {
	const prog = "team merge"
	usage := func() error { return io.Fail(2, "usage: team merge <pr> [--merge|--rebase|--squash] [--tag <name>]") }
	pr, err := need(io, prog, args, 0, "pull request number")
	if err != nil {
		return err
	}
	if _, ok := fsx.Digits(pr); !ok {
		return usage()
	}
	asked, tag := "", ""
	for rest := args[1:]; len(rest) > 0; {
		switch rest[0] {
		case "--merge", "--rebase", "--squash":
			asked = rest[0]
			rest = rest[1:]
		case "--tag":
			v, err := need(io, prog, rest, 1, "name of the tag")
			if err != nil {
				return err
			}
			tag = v
			rest = rest[2:]
		default:
			return usage()
		}
	}
	me := session()
	if err := stopOnUnread(io, me, "NOT MERGED", prog+" "+strings.Join(args, " ")); err != nil {
		return err
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	refuse := func(why string) error { return io.Fail(1, "NOT MERGED: "+why) }

	remote := r.Remote()
	method, _ := r.MergeMethod(asked)

	res := gh.Run(io.Cwd, "pr", "view", pr, "--json", "headRefOid,headRefName,baseRefName,state,mergeable,closingIssuesReferences,isCrossRepository")
	io.ErrRaw(res.Stderr)
	if !res.OK() {
		return run.Exit(res.Code)
	}
	info, err := ojson.Parse([]byte(res.Stdout))
	if err != nil {
		info = ojson.New()
	}
	if info.String("state") != "OPEN" {
		return refuse("#" + pr + " is not open")
	}
	head, branch, base := info.String("headRefOid"), info.String("headRefName"), info.String("baseRefName")
	own := state.Field(me, "issue")
	var closes []string
	refs, _ := info.Get("closingIssuesReferences").([]any)
	for _, ref := range refs {
		if o, ok := ref.(*ojson.Object); ok {
			closes = append(closes, o.String("number"))
		}
	}
	issue := repo.ClosedIssue(closes, branch, own)
	if issue == "" {
		issue = own
	}
	if issue == "" {
		return refuse("#" + pr + " closes no issue and this session has none: write Closes #<issue> in its description")
	}

	switch issueMode(io.Cwd, issue).Out() {
	case "pr":
	case "trunk":
		return refuse("issue #" + issue + " does not carry the label pr: push it to " + base + " with team push " + issue)
	default:
		return refuse("could not read the labels of #" + issue + ": try again")
	}
	if _, err := checkPasses(io, r, issue, head, refuse); err != nil {
		return err
	}
	if info.String("mergeable") == "CONFLICTING" {
		return refuse("#" + pr + " conflicts with " + base + ": merge " + remote + "/" + base + " into your branch (git fetch " + remote + " " + base + ", then git merge " + remote + "/" + base + "), resolve the conflicts, test, push it (git push " + remote + " " + branch + "), never a rebase with a forced push, and start over: the new head needs its code review and its QA again, where the issue carries them")
	}
	if tag != "" {
		there := proc.Run(io.Cwd, "git", "ls-remote", remote, "refs/tags/"+tag).Out()
		here := gitOut(io, "tag", "-l", tag)
		if there+here != "" {
			return refuse("the tag " + tag + " exists already")
		}
	}
	state.SetStage(me, "pushing")
	// With no check reported yet, they may not have started: looked at again until some are, for up to 5
	// minutes, unless none can come. Pending ones, none failed, may not have ended: looked at again until they
	// do, for up to 60.
	start, pending := 5, 60
	for _, knob := range []struct {
		name    string
		minutes *int
	}{{"MERGE_CHECKS_WAIT", &start}, {"MERGE_CHECKS_PENDING", &pending}} {
		if v := os.Getenv(knob.name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return io.Fail(2, knob.name+": "+v+": not a number of minutes")
			}
			*knob.minutes = n
		}
	}
	// No check can come with no workflow at the head and none the base branch requires; either unread, some may.
	cannot := func() bool {
		if has, ok := r.HasWorkflow(head); has || !ok {
			return false
		}
		requires, ok := r.RequiresChecks(base)
		return ok && !requires
	}
	bad, got := awaitChecks(io, pr, start, pending, func() (string, int) { return r.ChecksNotGreen(pr) }, cannot)
	switch got {
	case repo.ChecksGreen, repo.ChecksNone:
	case repo.ChecksFailed:
		return refuse("checks not green: " + bad)
	case repo.ChecksPending:
		return refuse("checks still pending after " + strconv.Itoa(pending) + " minutes: " + bad)
	default:
		if bad == "" {
			bad = "no answer"
		}
		return refuse("could not read the checks of #" + pr + ": " + bad)
	}

	// Only the head that was reviewed and checked: a push in between makes GitHub refuse the merge.
	merging := proc.Cmd{Dir: io.Cwd, Env: gh.Env(nil), Stdout: io.Out}.Run("gh", "pr", "merge", pr, "--"+method, "--match-head-commit", head)
	failed := merging.Code
	sha, read := r.MergeCommitOf(pr, base, head)
	if sha == "" && failed != 0 {
		// GitHub refused it: review threads not resolved are named, as checks not green are; any other refusal
		// in GitHub's words.
		if open, ok := r.OpenThreads(pr); ok && len(open) > 0 {
			return refuse(threadsNotResolved(open))
		}
	}
	io.ErrRaw(merging.Stderr)
	if sha == "" {
		if failed != 0 {
			return run.Exit(failed)
		}
		// A merge queue, or GitHub failing to say how the merge went.
		what := "GitHub has not merged #" + pr
		if !read {
			what = "the merge commit of #" + pr + " could not be read"
		}
		tagged := ""
		if tag != "" {
			tagged = ", tag its merge commit " + tag + ", push the tag"
		}
		return refuse("gh pr merge answered, but " + what + ": look at it there, and once it is merged delete its branch" + tagged + " and go on with team main-ci " + pr + " --wait")
	}
	if failed == 0 {
		io.Println("merged #" + pr + " to " + base + " (" + method + ")")
	} else {
		io.Println("merged #" + pr + " to " + base + " (" + method + "): gh pr merge failed, but the merge landed")
	}
	if me != "" {
		n, _ := ojson.ParseValue([]byte(pr))
		state.StatusSet(me, func(o *ojson.Object) {
			o.Set("merged", n)
			o.Del("pushed")
			o.Del("pushed_at")
			o.Set("stage", "CI")
		})
		state.Set(me, "working", "merged #"+pr+" to "+base+", waits for its run")
	}
	code := 0
	if tag != "" {
		git(io, "fetch", "-q", remote, base)
		switch {
		case !git(io, "tag", "-m", tag, tag, sha):
			io.Errln("#" + pr + " is merged, but its merge commit " + sha + " is not tagged " + tag + ": git says why above; tag it and push the tag yourself")
			code = 1
		case git(io, "push", "-q", remote, "refs/tags/"+tag):
			io.Println("tagged " + run.Short(sha) + " " + tag + " on " + remote)
		default:
			io.Errln("#" + pr + " is merged, but its tag " + tag + " is not pushed: git says why above; push it with git push " + remote + " refs/tags/" + tag)
			code = 1
		}
	}
	if info.String("isCrossRepository") == "false" {
		r.DeleteBranch(remote, branch, sha, base)
	}
	io.Println("next: team main-ci " + pr + " --wait, in the background")
	return run.Status(code)
}

// threadsNotResolved is why team merge refuses a pull request whose review threads are not all resolved: how
// many, then the link of each one's first comment, one per line.
func threadsNotResolved(open []string) string {
	why := strconv.Itoa(len(open)) + " review threads are not resolved"
	if len(open) == 1 {
		why = "1 review thread is not resolved"
	}
	for _, link := range open {
		if link != "" {
			why += "\n" + link
		}
	}
	return why
}

// landingMark is where team push keeps, while the worktree is on the commit it pushes, the branch to go back to and
// that commit, `<branch>\t<commit>`: in the worktree's own git folder. A team push cut off meanwhile leaves it, and
// the next one puts the worktree back on its branch.
func landingMark(io run.IO) string {
	return proc.Run(io.Cwd, "git", "rev-parse", "--path-format=absolute", "--git-path", "team-push-landing").Out()
}

// deliver pushes the commit to the default branch of the remote, through the repository's pre-push hook, with the
// worktree checked out on it, detached, for that push: a hook that reads the checkout reads what is pushed, with
// the worktree's dependencies. Then the branch again, pushed or not; meanwhile the mark keeps the branch, for a
// team push cut off (landingMark). It tells whether the remote took the commit; a commit it cannot check out
// refuses, with git's words, nothing pushed. A branch it cannot check out again is said, the mark kept: the next
// team push puts it back.
func deliver(io run.IO, mark, remote, base, branch, commit string, refuse func(string) error) (bool, error) {
	if err := os.WriteFile(mark, []byte(branch+"\t"+commit+"\n"), 0o644); err != nil {
		return false, refuse("could not write " + mark + ": " + err.Error())
	}
	if said, ok := gitSaid(io, "checkout", "-q", "--detach", commit); !ok {
		_ = os.Remove(mark) // the worktree never left its branch: the mark is stale, and read as such
		return false, refuse("could not check out " + run.Short(commit) + ", the commit to push: " + said)
	}
	took := git(io, "push", "-q", remote, commit+":refs/heads/"+base)
	if said, ok := gitSaid(io, "checkout", "-q", branch); !ok {
		io.Errln("the worktree is left on " + run.Short(commit) + ", the commit pushed: " + branch + " could not be checked out again (" + said + "); the next team push puts it back")
		return took, nil
	}
	_ = os.Remove(mark) // back on its branch: the mark is stale, and read as such
	return took, nil
}
