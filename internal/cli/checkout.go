package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/fsx"
	"github.com/alessandrolattao/team/internal/ojson"
	"github.com/alessandrolattao/team/internal/proc"
	"github.com/alessandrolattao/team/internal/repo"
	"github.com/alessandrolattao/team/internal/run"
	"github.com/alessandrolattao/team/internal/state"
)

// orderQueue is the queue's ids in the order the scheduler would choose them at now. The one the checkout is
// kept for first; then the ones that waited forever (queued by an older version: no line of times, or joined
// at 0 once they requested again), in their order; then the highest (minutes waited + its minutes) / its
// minutes, which orders as minutes waited / its minutes, on a tie the one that joined first. times are the
// lines of checkout.queue.times, `<id>\t<when it joined>\t<its minutes>`; a line whose time or minutes are not
// whole numbers (the minutes at least 1) does not count, and of two lines of one id the last counts.
func orderQueue(queue, times []string, kept string, now int64) []string {
	type entry struct {
		id     string
		rank   int
		key    float64
		joined int64
	}
	at, mins := map[string]int64{}, map[string]int64{}
	for _, l := range times {
		f := strings.Split(l, "\t")
		if len(f) < 3 {
			continue
		}
		t, okT := fsx.Digits(f[1])
		m, okM := fsx.Digits(f[2])
		if !okT || !okM || f[2][0] == '0' {
			continue
		}
		at[f[0]], mins[f[0]] = t, m
	}
	var list []entry
	seen := map[string]bool{}
	for _, l := range queue {
		id, _, _ := strings.Cut(l, "\t")
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		e := entry{id: id, rank: 1}
		if m, ok := mins[id]; id == kept {
			e.rank = 0
		} else if ok && at[id] > 0 {
			waited := max(now-at[id], 0)
			e.rank, e.key, e.joined = 2, float64(waited)/float64(60*m), at[id]
		}
		list = append(list, e)
	}
	slices.SortStableFunc(list, func(a, b entry) int {
		switch {
		case a.rank != b.rank:
			return a.rank - b.rank
		case a.key > b.key:
			return -1
		case a.key < b.key:
			return 1
		case a.joined < b.joined:
			return -1
		case a.joined > b.joined:
			return 1
		}
		return 0
	})
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.id
	}
	return out
}

// scheduler is one run of team checkout-scheduler on a repository's main checkout files.
type scheduler struct {
	io                        run.IO
	r                         *repo.Repo
	me                        string
	lock, queue, times, woken string
	kept                      string
	keptUntil                 int64
}

// usable tells whether the session is not done and has a heartbeat from the last 10 minutes, so a session
// restarted (a plugin update, a resume) keeps its place in the checkout and in the queue.
func usable(id string) bool {
	if !fsx.IsFile(state.File(id, "status")) || state.Field(id, "state") == "done" {
		return false
	}
	t, ok := fsx.Number(state.File(id, "alive"))
	return ok && clock.Unix()-t <= 600
}

// heldBy is the holder as comments name it, with as-is after its name when it took the checkout as it is (the
// lock's fourth line).
func (s *scheduler) heldBy(id string) string {
	if fsx.Line(s.lock, 4) == "as-is" {
		return repo.AddressOf(id) + " as-is"
	}
	return repo.AddressOf(id)
}

// waits tells whether the session is in the queue.
func (s *scheduler) waits(id string) bool { return slices.Contains(fsx.Lines(s.queue), id) }

// writeLines writes the lines, each with its newline, in place of the file, through a temporary file beside it.
func writeLines(path string, lines []string) {
	text := ""
	for _, l := range lines {
		text += l + "\n"
	}
	_ = fsx.WriteAtomic(path, path+".tmp", text) // as mv left it when it failed: as it was
}

// leave takes the session out of the queue, and its line of times with it.
func (s *scheduler) leave(id string) {
	var q, t []string
	for _, l := range fsx.Lines(s.queue) {
		if l != id {
			q = append(q, l)
		}
	}
	writeLines(s.queue, q)
	for _, l := range fsx.Lines(s.times) {
		if f, _, _ := strings.Cut(l, "\t"); f != id {
			t = append(t, l)
		}
	}
	writeLines(s.times, t)
}

// ordered is the queue in the scheduler's order now (orderQueue).
func (s *scheduler) ordered() []string {
	return orderQueue(fsx.Lines(s.queue), fsx.Lines(s.times), s.kept, clock.Unix())
}

// reorder writes the queue in the scheduler's order, which its readers (the board, the developer's pane, the
// resumes) read as it is.
func (s *scheduler) reorder() { writeLines(s.queue, s.ordered()) }

// keep: the free checkout stays kept for the one chosen, while it is in the queue, usable, and woken less than 5
// minutes ago. Otherwise it leaves the queue, so do the ones gone or done, and of the ones left the scheduler
// chooses the next: it is woken, and the checkout is kept for it. Sets kept and keptUntil, "" with none.
func (s *scheduler) keep() {
	s.kept = fsx.Line(s.woken, 1)
	at, ok := fsx.Digits(fsx.Line(s.woken, 2))
	if !ok {
		at = 0
	}
	s.keptUntil = at + repo.KeptS
	if s.kept != "" && s.waits(s.kept) && usable(s.kept) && clock.Unix() < s.keptUntil {
		return
	}
	if s.kept != "" {
		s.leave(s.kept)
	}
	s.kept = ""
	_ = os.Remove(s.woken) // none to remove is fine
	for _, waiting := range strings.Fields(fsx.Read(s.queue)) {
		if !usable(waiting) {
			s.leave(waiting)
		}
	}
	order := s.ordered()
	if len(order) == 0 {
		return
	}
	next := order[0]
	now := clock.Unix()
	_ = fsx.Append(state.File(next, "wake"), strconv.FormatInt(now, 10)+"\tcheckout\tthe main checkout is free: take it now with team checkout-scheduler checkout-request --minutes N\t\n") // a usable session has its folder
	_ = fsx.Write(s.woken, next+"\n"+strconv.FormatInt(now, 10)+"\n")                                                                                                                       // without it the checkout is kept for nobody, and the next run chooses again
	s.kept, s.keptUntil = next, now+repo.KeptS
}

// join puts this session in the queue, with its minutes. One already there keeps when it joined (none known,
// for one an older version queued: it waited forever).
func (s *scheduler) join(minutes string) {
	joined := ""
	var others []string
	for _, l := range fsx.Lines(s.times) {
		f := strings.Split(l, "\t")
		if f[0] == s.me {
			if joined == "" && len(f) > 1 {
				joined = f[1]
			}
			continue
		}
		others = append(others, l)
	}
	if joined == "" {
		if s.waits(s.me) {
			joined = "0"
		} else {
			joined = strconv.FormatInt(clock.Unix(), 10)
		}
	}
	if !s.waits(s.me) {
		_ = fsx.Append(s.queue, s.me+"\n") // as echo >> left it when it failed
	}
	writeLines(s.times, append(others, s.me+"\t"+joined+"\t"+minutes))
	s.reorder()
}

// git runs git on the main checkout, its output and error output the command's own.
func (s *scheduler) git(args ...string) proc.Result {
	return proc.Cmd{Dir: s.io.Cwd, Stdout: s.io.Out, Stderr: s.io.Err}.Run("git", append([]string{"-C", s.r.Root}, args...)...)
}

// gitOut is git's output on the main checkout, its error output the command's own.
func (s *scheduler) gitOut(args ...string) proc.Result {
	return proc.Cmd{Dir: s.io.Cwd, Stderr: s.io.Err}.Run("git", append([]string{"-C", s.r.Root}, args...)...)
}

// againWaits are the pauses before each new try of a branch fetched in the main checkout: two, a few seconds
// apart.
var againWaits = []time.Duration{clock.Seconds(3), clock.Seconds(3)}

// fetchedAgain runs try, a fetch in the main checkout and what follows it, and when it fails tries again after
// each of againWaits: another fetch in the same repository at that moment (a session's, a tool's) may fail it. It
// tells whether a try passed; a signal ends the wait, as a failure.
func fetchedAgain(ctx context.Context, try func() bool) bool {
	for n := 0; ; n++ {
		if try() {
			return true
		}
		if n == len(againWaits) || clock.Sleep(ctx, againWaits[n]) != nil {
			return false
		}
	}
}

// updateBase brings the default branch, checked out in the main checkout, up to the remote's: git fetch of it,
// then a fast-forward to its remote-tracking branch, which, unlike git pull, never reads FETCH_HEAD, the file
// another fetch in the same repository may be writing at that moment; tried again when either fails
// (fetchedAgain). failed is the git command that failed the last try, "" once it is updated.
func updateBase(ctx context.Context, git func(args ...string) bool, remote, base string) (failed string) {
	fetchedAgain(ctx, func() bool {
		switch {
		case !git("fetch", "-q", remote, base):
			failed = "git fetch of " + base + " from " + remote
		case !git("merge", "-q", "--ff-only", remote+"/"+base):
			failed = "git merge --ff-only of " + remote + "/" + base
		default:
			failed = ""
		}
		return failed == ""
	})
	return failed
}

// checkoutScheduler is the checkout scheduler. The main checkout is one, and only one stack (sst dev and the
// like) runs on it: an agent that needs it to test requests it here, the others wait their turn.
//
//	team checkout-scheduler checkout-request --minutes N
//	    puts the main checkout on your pushed branch (detached), as fetched from origin, and holds it for you
//	    (GRANTED); N is your estimate of how long you hold it, in minutes. When another agent holds it, or it is
//	    kept for the one chosen next, you join the queue (QUEUED, exit 3): the plugin wakes you when it is yours.
//	    A fetch or a switch that fails (another fetch there, a git command still holding the index, a
//	    checkout-release finishing) is tried again twice, a few seconds apart. When the head of your worktree
//	    is another commit (one not pushed), a line after GRANTED says so, with both commits.
//	team checkout-scheduler checkout-request --as-is --minutes N
//	    holds it the same way, without changing what is checked out there: to try what already runs in it (your
//	    change, pushed, on a stack running on the default branch)
//	team checkout-scheduler checkout-release
//	    stop what you started there first: the checkout goes back to the default branch, fetched from origin
//	    and fast-forwarded, and the next one is chosen. A fetch or a fast-forward that fails is tried again
//	    twice, a few seconds apart; still failing, the checkout is given back all the same, on the default
//	    branch as it was: git's error, then a line that says it was not updated, and exit 1. Run by one that
//	    waits in the queue, it leaves the queue: its request ends, and the next in the queue moves up
//	team checkout-scheduler checkout-status
//	    who holds it (with as-is after its name when it got it as-is), its minutes, since when; or whom the free
//	    checkout is kept for; then who waits, in the order they would be chosen now
//	team checkout-scheduler checkout-schedule
//	    the daemon's cycle: lets the time the checkout is kept for the chosen one run out, and chooses
//
// The queue's order is Highest Response Ratio Next (orderQueue): when the checkout is free, of the waiting ones
// still usable the next is the one with the highest (minutes waited + its minutes) / its minutes, on a tie the
// one that joined first. It is woken, and the checkout is kept for it 5 minutes; not granted by then, or no
// longer usable, it leaves the queue and the next is chosen.
func checkoutScheduler(io run.IO, args []string) error {
	const prog = "team checkout-scheduler"
	action, err := need(io, prog, args, 0, "checkout-request, checkout-release, checkout-status or checkout-schedule")
	if err != nil {
		return err
	}
	// checkout-request [--as-is] --minutes N: N is a whole number of at least 1. Anything else after
	// checkout-request is refused, so a mistyped option never moves the checkout.
	asIs, minutes := false, ""
	misused := func() error {
		return io.Fail(2, "usage: team checkout-scheduler checkout-request [--as-is] --minutes N")
	}
	if action == "checkout-request" {
		for rest := args[1:]; len(rest) > 0; rest = rest[1:] {
			switch rest[0] {
			case "--as-is":
				if asIs {
					return misused()
				}
				asIs = true
			case "--minutes":
				if len(rest) < 2 {
					return misused()
				}
				minutes = rest[1]
				rest = rest[1:]
			default:
				return misused()
			}
		}
		// Leading zeros go, so 05 is 5.
		minutes = strings.TrimLeft(minutes, "0")
		if _, ok := fsx.Digits(minutes); !ok {
			return io.Fail(2, "team checkout-scheduler checkout-request needs --minutes N, N your estimate of how long you hold the checkout: a whole number of minutes, at least 1")
		}
	}
	r, err := repo.Resolve(io, prog)
	if err != nil {
		return err
	}
	s := &scheduler{io: io, r: r, me: session(),
		lock: r.Path("checkout"), queue: r.Path("checkout.queue"), times: r.Path("checkout.queue.times"), woken: r.Path("checkout.woken")}
	// A checkout-request of a branch fetches it from the repository's remote, and a checkout-release fetches the
	// default branch from it.
	remote := r.Remote()

	// One command at a time reads and changes the lock and the queue. A mutex left by a killed run is dropped
	// after two minutes.
	mutex := r.Path("checkout.mutex")
	for n := 0; ; {
		if os.Mkdir(mutex, 0o755) == nil {
			break
		}
		if fsx.OlderThan(mutex, 2) {
			_ = os.Remove(mutex) // another run may have dropped it first
			continue
		}
		n++
		if n >= 120 {
			return io.Fail(1, "the checkout lock is busy, try again")
		}
		_ = clock.Sleep(io.Context(), clock.Seconds(1)) // as sleep 1: a signal ends the command
	}
	defer func() { _ = os.Remove(mutex) }() // gone already is fine
	// The next run must not wait two minutes for a run that is gone.
	defer atSignal(-1, func() { _ = os.Remove(mutex) })() // gone already is fine
	for _, f := range []string{s.queue, s.times} {
		_ = fsx.Touch(f) // a file that cannot be made reads as empty
	}

	holder := fsx.Line(s.lock, 1)
	// A holder that is gone, or done, holds nothing any more.
	if holder != "" && holder != s.me && !usable(holder) {
		holder = ""
		_ = os.Remove(s.lock) // gone already is fine
	}
	// Free: kept for the one chosen, or the next chosen now.
	if holder == "" {
		s.keep()
	}
	s.reorder()

	switch action {
	case "checkout-status":
		switch {
		case holder != "":
			io.Println("held by " + r.HolderShown() + ", on " + fsx.Line(s.lock, 3))
		case s.kept != "":
			io.Println("free, kept for " + repo.AddressOf(s.kept) + " until " + repo.Clock(s.keptUntil) + ", on " + s.gitOut("rev-parse", "--abbrev-ref", "HEAD").Out())
		default:
			io.Println("free, on " + s.gitOut("rev-parse", "--abbrev-ref", "HEAD").Out())
		}
		for _, waiting := range fsx.Lines(s.queue) {
			if waiting != "" {
				io.Println("waiting: " + r.WaitingShown(waiting))
			}
		}
	case "checkout-schedule":
		// What it does, every run does: the time kept for the chosen one runs out, the next is chosen.
	case "checkout-request":
		return s.request(holder, remote, minutes, asIs)
	case "checkout-release":
		return s.release(holder, remote)
	default:
		return io.Fail(2, "usage: team checkout-scheduler checkout-request [--as-is] --minutes N|checkout-release|checkout-status|checkout-schedule")
	}
	return nil
}

func (s *scheduler) request(holder, remote, minutes string, asIs bool) error {
	io, r, me := s.io, s.r, s.me
	if me == "" {
		return io.Fail(2, "run it from an agent's session")
	}
	if holder != "" && holder != me {
		s.join(minutes)
		state.Set(me, "others", "queued for the checkout (held by "+s.heldBy(holder)+")")
		io.Println("QUEUED: " + s.heldBy(holder) + " holds the checkout; you are in the queue and the plugin wakes you when it is yours")
		return run.Exit(3)
	}
	if holder == "" && s.kept != "" && s.kept != me {
		s.join(minutes)
		state.Set(me, "others", "queued for the checkout (kept for "+repo.AddressOf(s.kept)+")")
		io.Println("QUEUED: the checkout is kept for " + repo.AddressOf(s.kept) + " until " + repo.Clock(s.keptUntil) + "; you are in the queue and the plugin wakes you when it is yours")
		return run.Exit(3)
	}
	branch := ""
	if !asIs {
		branch = state.Field(me, "branch")
		if branch == "" {
			return io.Fail(1, "no branch recorded for this session")
		}
	}
	if holder != me && s.gitOut("status", "--porcelain", "--untracked-files=no").Out() != "" {
		return io.Fail(1, `the main checkout has local changes: they are not yours, ask the tech lead (team comment <issue> "tech lead")`)
	}
	if !asIs {
		// The branch as fetched is its remote-tracking branch, never FETCH_HEAD, the file another fetch in the same
		// repository may be writing at that moment. Tried again when either fails (fetchedAgain): another fetch
		// there, or another git command on the main checkout (a checkout-release still finishing) holding git's
		// index.lock. The last failure is git's own.
		fetched, code, said := false, 0, ""
		if !fetchedAgain(io.Context(), func() bool {
			res := s.git("fetch", "-q", remote, branch)
			if fetched, code = res.OK(), res.Code; !fetched {
				return false
			}
			var switched bool
			said, switched = gitSaid(io, "-C", r.Root, "switch", "-q", "--detach", remote+"/"+branch)
			return switched
		}) {
			if !fetched {
				return run.Exit(code)
			}
			return io.Fail(1, said)
		}
	} else {
		// As it is: what is checked out there stays, and the lock says so on its fourth line.
		res := s.gitOut("rev-parse", "--abbrev-ref", "HEAD")
		if !res.OK() {
			return run.Exit(res.Code)
		}
		branch = res.Out()
	}
	res := s.gitOut("rev-parse", "HEAD")
	if !res.OK() {
		return run.Exit(res.Code)
	}
	tested := res.Out()
	// The fourth line is as-is or empty, the fifth the holder's minutes.
	asLine := ""
	if asIs {
		asLine = "as-is"
	}
	if err := fsx.Write(s.lock, me+"\n"+strconv.FormatInt(clock.Unix(), 10)+"\n"+branch+"\n"+asLine+"\n"+minutes+"\n"); err != nil {
		return io.Fail(1, err.Error())
	}
	s.leave(me)
	_ = os.Remove(s.woken) // none to remove is fine
	// What QA passes or fails is the head tested here (team qa), not whatever the branch has by then.
	state.StatusSet(me, func(o *ojson.Object) {
		o.Set("place", "checkout")
		o.Set("tested_head", tested)
	})
	state.Set(me, "working", "testing in the checkout")
	short := s.gitOut("rev-parse", "--short", "HEAD").Out()
	if !asIs {
		io.Println("GRANTED: the main checkout " + r.Root + " is on " + branch + " at " + short + ", detached; test there, then team checkout-scheduler checkout-release")
		// A developer's worktree whose head is another commit (one not pushed, a merge not pushed yet): the answer
		// says so, with both. A session with no worktree (a QA agent, in the main checkout) has none to compare.
		if cwd := fsx.Read(state.File(me, "cwd")); r.IsWorktree(cwd) {
			if own := proc.Run(cwd, "git", "rev-parse", "HEAD"); own.OK() && own.Out() != tested {
				io.Println(short + " is " + branch + " as pushed, not the head of your worktree, " + proc.Run(cwd, "git", "rev-parse", "--short", "HEAD").Out())
			}
		}
	} else {
		io.Println("GRANTED as-is: the main checkout " + r.Root + " stays on " + branch + " at " + short + "; test there, then team checkout-scheduler checkout-release")
	}
	return nil
}

func (s *scheduler) release(holder, remote string) error {
	io, r, me := s.io, s.r, s.me
	if me != "" && holder != me && s.waits(me) {
		return s.leaveQueue(holder)
	}
	if me == "" || holder != me {
		return io.Fail(1, "you do not hold the checkout")
	}
	if s.gitOut("status", "--porcelain", "--untracked-files=no").Out() != "" {
		return io.Fail(1, "the main checkout has local changes: commit and push them on your branch, or drop them, then give it back")
	}
	base := r.BaseBranch()
	if res := s.git("switch", "-q", base); !res.OK() {
		return run.Exit(res.Code)
	}
	// An update that fails has said why on the error output: the checkout is given back all the same, on the
	// default branch as it was, and the command says so and fails.
	failed := updateBase(io.Context(), func(args ...string) bool { return s.git(args...).OK() }, remote, base)
	_ = os.Remove(s.lock) // gone already is fine
	cwd := fsx.Read(state.File(me, "cwd"))
	place := ""
	if r.IsWorktree(cwd) {
		first, _, _ := strings.Cut(filepath.Base(cwd), "-")
		place = "worktree " + first
	}
	state.StatusSet(me, func(o *ojson.Object) { o.Set("place", place) })
	state.Set(me, "working", "gave the checkout back")
	s.keep()
	s.reorder()
	next := ""
	if s.kept != "" {
		next = ", " + repo.AddressOf(s.kept) + " is next"
	}
	if failed != "" {
		return io.Fail(1, "given back, but not updated: "+failed+" failed, so the checkout is on "+base+" as it was"+next)
	}
	io.Println("given back: the checkout is on " + base + next)
	return nil
}

// leaveQueue takes this session, which waits in the queue, out of it: its request ends, and the others move up.
// When the free checkout was kept for it, the next is chosen now, woken, and the checkout kept for that one. Its
// state is no longer the wait for the checkout.
func (s *scheduler) leaveQueue(holder string) error {
	s.leave(s.me)
	if holder == "" {
		s.keep()
	}
	s.reorder()
	state.Set(s.me, "working", "left the queue of the main checkout")
	s.io.Println("left the queue of the main checkout")
	return nil
}
