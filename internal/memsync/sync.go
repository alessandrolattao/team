package memsync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/alessandrolattao/team/internal/clock"
	"github.com/alessandrolattao/team/internal/cluster"
	"github.com/alessandrolattao/team/internal/fsx"
)

// Quiet is how long a file goes without a change before its change is sent.
const Quiet = time.Second

// ExchangeEvery is how often two machines exchange their index, besides when they connect.
const ExchangeEvery = 10 * time.Minute

// The kinds of request on /team/memory/1.
const (
	KindFile  = "file"
	KindIndex = "index"
)

// The outcomes of a file received, in the answer.
const (
	OutSame     = "same"
	OutTake     = "take"
	OutKeep     = "keep"
	OutConflict = "conflict"
	OutSkip     = "skip" // the receiver does not sync that account
)

// Request is one request of the stream /team/memory/1: a file or its removal (file), or the index of the accounts
// both machines share (index), by account then key; Machine is the sender's name.
type Request struct {
	Kind    string                       `json:"kind"`
	Machine string                       `json:"machine"`
	File    *File                        `json:"file,omitempty"`
	Index   map[string]map[string]Remote `json:"index,omitempty"`
}

// File is a file as it travels: its account (named with ~), project folder and name, its sha256 ("" for a
// removal), its modification time (of the removal for one), the last hash both machines agreed on, and its
// content.
type File struct {
	Account string `json:"account"`
	Project string `json:"project"`
	Name    string `json:"name"`
	Hash    string `json:"hash,omitempty"`
	MTime   int64  `json:"mtime"`
	Agreed  string `json:"agreed,omitempty"`
	Data    []byte `json:"data,omitempty"`
}

// Answer is the answer to a request: for a file, its outcome, and for keep and conflict the receiver's own
// version, which the sender resolves alike; for an index, the receiver's index of those accounts.
type Answer struct {
	OK      bool                         `json:"ok"`
	Text    string                       `json:"text,omitempty"`
	Outcome string                       `json:"outcome,omitempty"`
	Theirs  *File                        `json:"theirs,omitempty"`
	Index   map[string]map[string]Remote `json:"index,omitempty"`
}

// Peer is another machine on or paused, with the accounts (named with ~) whose folder it has.
type Peer struct {
	ID       string
	Machine  string
	Accounts []string
}

// Config is what the sync works with: this machine's name, the index's file, the daemon's log, a request to
// another machine, and the machines on or paused, this one left out.
type Config struct {
	Machine string
	Path    string
	Log     func(string)
	Ask     func(ctx context.Context, peer string, req Request) (Answer, error)
	Peers   func() []Peer
}

// Syncer is the memory sync of this machine.
type Syncer struct {
	cfg     Config
	watcher *fsnotify.Watcher

	mu       sync.Mutex
	store    *Store
	accounts map[string]string // the accounts synced here: name -> folder

	tickMu sync.Mutex
	lastEx map[string]time.Time // peer ID -> its last index exchange started, while it is up

	quietMu sync.Mutex
	last    map[string]time.Time // path -> its last change
	waiting map[string]bool      // path -> a send waits for it to be quiet

	workMu  sync.Mutex
	closed  bool           // Close has started: no work starts
	work    sync.WaitGroup // the work under way in goroutines of the sync's own, which Close waits for
	running int            // those goroutines running now
	started int            // those goroutines started so far
}

// New is the memory sync, its index read from cfg.Path.
func New(cfg Config) (*Syncer, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &Syncer{cfg: cfg, watcher: w, store: LoadStore(cfg.Path), accounts: map[string]string{},
		lastEx: map[string]time.Time{}, last: map[string]time.Time{}, waiting: map[string]bool{}}, nil
}

// Close stops the watches and waits for the work under way in goroutines of the sync's own to end; none starts
// after it.
func (s *Syncer) Close() error {
	err := s.watcher.Close()
	s.workMu.Lock()
	s.closed = true
	s.workMu.Unlock()
	s.work.Wait()
	return err
}

// spawn runs f in a goroutine of the sync's own, which Close waits for; once Close has started, it does not run it.
func (s *Syncer) spawn(f func()) {
	s.workMu.Lock()
	defer s.workMu.Unlock()
	if s.closed {
		return
	}
	s.running++
	s.started++
	s.work.Go(func() {
		defer func() {
			s.workMu.Lock()
			s.running--
			s.workMu.Unlock()
		}()
		f()
	})
}

// inFlight is how many goroutines of the sync's own are running now, and how many it started so far.
func (s *Syncer) inFlight() (running, started int) {
	s.workMu.Lock()
	defer s.workMu.Unlock()
	return s.running, s.started
}

// projectsOf is an account's projects folder.
func projectsOf(folder string) string { return filepath.Join(folder, "projects") }

// memoryOf is a project's memory folder in an account.
func memoryOf(folder, project string) string {
	return filepath.Join(projectsOf(folder), project, "memory")
}

// save writes the index. The caller holds s.mu.
func (s *Syncer) save() {
	if err := cluster.WriteJSON(s.cfg.Path, s.store); err != nil {
		s.cfg.Log("memory: " + filepath.Base(s.cfg.Path) + " not written: " + err.Error())
	}
}

// SetAccounts makes those the accounts synced here (name -> folder, each folder there), and looks at once for
// their memory folders: each one not watched yet is watched, and each file changed since the index last saw it
// is sent. The daemon calls it at each cycle.
func (s *Syncer) SetAccounts(ctx context.Context, accounts map[string]string) {
	s.mu.Lock()
	s.accounts = accounts
	s.store.Expire(clock.Now())
	for _, p := range s.cfg.Peers() {
		s.store.Machines[p.ID] = p.Machine
	}
	s.save()
	s.mu.Unlock()
	names := make([]string, 0, len(accounts))
	for n := range accounts {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		s.scan(ctx, n)
	}
}

// folderOf is the folder of an account synced here, "" when it is not one.
func (s *Syncer) folderOf(account string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accounts[account]
}

// watching tells whether the folder is watched.
func (s *Syncer) watching(dir string) bool { return slices.Contains(s.watcher.WatchList(), dir) }

// watch watches a folder not watched yet.
func (s *Syncer) watch(dir string) {
	if s.watching(dir) {
		return
	}
	if err := s.watcher.Add(dir); err != nil {
		s.cfg.Log("memory: " + dir + " is not watched: " + err.Error())
	}
}

// scan looks at an account's memory folders: each one is watched, and each file is checked against the index,
// its removal too.
func (s *Syncer) scan(ctx context.Context, account string) {
	folder := s.folderOf(account)
	if folder == "" {
		return
	}
	projects := projectsOf(folder)
	if fsx.IsDir(projects) {
		s.watch(projects)
	}
	seen := map[string]bool{}
	dirs, _ := os.ReadDir(projects) // an account with no projects folder has no memory
	for _, d := range dirs {
		mem := filepath.Join(projects, d.Name(), "memory")
		if !d.IsDir() || !fsx.IsDir(mem) {
			continue
		}
		s.watch(mem)
		files, _ := os.ReadDir(mem) // a folder gone meanwhile has nothing to send
		for _, f := range files {
			seen[Key(d.Name(), f.Name())] = true
			s.local(ctx, account, d.Name(), f.Name())
		}
	}
	s.mu.Lock()
	var gone []string
	for k, e := range s.store.Account(account).Files {
		if !e.Removed && !seen[k] {
			gone = append(gone, k)
		}
	}
	s.mu.Unlock()
	for _, k := range gone {
		project, name := SplitKey(k)
		s.local(ctx, account, project, name)
	}
}

// Run handles the watches' events until the context ends: a change in a memory folder is sent once the file is
// quiet for Quiet; a change in a projects folder has its memory folders looked for.
func (s *Syncer) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case err, ok := <-s.watcher.Errors:
			if !ok {
				return
			}
			s.cfg.Log("memory: the watch reports " + err.Error())
		case ev, ok := <-s.watcher.Events:
			if !ok {
				return
			}
			if ev.Has(fsnotify.Chmod) && !ev.Has(fsnotify.Write) && !ev.Has(fsnotify.Create) && !ev.Has(fsnotify.Remove) && !ev.Has(fsnotify.Rename) {
				continue
			}
			s.event(ctx, ev.Name)
		}
	}
}

// event is a change of that path, in a watched folder.
func (s *Syncer) event(ctx context.Context, path string) {
	dir, name := filepath.Split(path)
	dir = filepath.Clean(dir)
	s.mu.Lock()
	accounts := s.accounts
	s.mu.Unlock()
	for account, folder := range accounts {
		projects := projectsOf(folder)
		switch {
		case dir == projects:
			s.scan(ctx, account)
			return
		case filepath.Base(dir) == "memory" && filepath.Dir(filepath.Dir(dir)) == projects:
			project := filepath.Base(filepath.Dir(dir))
			s.whenQuiet(ctx, path, func() { s.local(ctx, account, project, name) })
			return
		}
	}
}

// whenQuiet runs do once the path has gone Quiet without a change; a change meanwhile waits again.
func (s *Syncer) whenQuiet(ctx context.Context, path string, do func()) {
	s.quietMu.Lock()
	s.last[path] = clock.Now()
	if s.waiting[path] {
		s.quietMu.Unlock()
		return
	}
	s.waiting[path] = true
	s.quietMu.Unlock()
	s.spawn(func() {
		for {
			s.quietMu.Lock()
			wait := s.last[path].Add(Quiet).Sub(clock.Now())
			if wait <= 0 {
				delete(s.waiting, path)
				delete(s.last, path)
				s.quietMu.Unlock()
				break
			}
			s.quietMu.Unlock()
			if clock.Sleep(ctx, wait) != nil {
				return
			}
		}
		do()
	})
}

// readVersion is a file of a memory folder as it is now, and false when the sync does not carry it (a folder, a
// link, over MaxSize, unreadable).
func readVersion(path, machine string) (Version, bool) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Version{Machine: machine}, true
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > MaxSize {
		return Version{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > MaxSize {
		return Version{}, false
	}
	return Version{Hash: HashOf(data), MTime: st.ModTime().UnixNano(), Data: data, Machine: machine}, true
}

// errBusy is a memory file changed less than Quiet ago, or while it was read: maybe being written, so an exchange
// leaves it to the next one.
var errBusy = errors.New("changed less than " + Quiet.String() + " ago: maybe being written, left to the next exchange")

// recent tells whether a file's modification time is less than Quiet away from now, either way, as the file
// system's clock and this one may differ by a tick: a file maybe being written, as the watch waits Quiet before it
// looks at one.
func recent(st os.FileInfo) bool {
	d := clock.Now().Sub(st.ModTime())
	return d < Quiet && d > -Quiet
}

// readSettled is readVersion for an exchange: errBusy, the file left alone, when it changed less than Quiet ago or
// while it was read.
func readSettled(path, machine string) (Version, bool, error) {
	before, errBefore := os.Lstat(path)
	if errBefore == nil && recent(before) {
		return Version{}, false, errBusy
	}
	v, ok := readVersion(path, machine)
	after, errAfter := os.Lstat(path)
	switch {
	case (errBefore == nil) != (errAfter == nil): // written or removed meanwhile
		return Version{}, false, errBusy
	case errAfter == nil && (recent(after) || !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size()):
		return Version{}, false, errBusy
	}
	return v, ok, nil
}

// local looks at a file of a memory folder here: changed since the index last saw it (written, or removed), the
// index records it and the change goes to every machine that has that account and has not agreed on it yet. A file
// as the index has it (a write of the sync's own among them) goes nowhere.
func (s *Syncer) local(ctx context.Context, account, project, name string) {
	if !validPart(project) || !validPart(name) {
		return
	}
	s.mu.Lock()
	folder := s.accounts[account]
	if folder == "" {
		s.mu.Unlock()
		return
	}
	path := filepath.Join(memoryOf(folder, project), name)
	a := s.store.Account(account)
	k := Key(project, name)
	e := a.Files[k]
	v, ok := readVersion(path, s.cfg.Machine)
	if !ok || (e == nil && v.Gone()) || (e != nil && e.Hash == v.Hash && (e.MTime == v.MTime || v.Gone())) {
		s.mu.Unlock()
		return
	}
	if e == nil {
		e = &Entry{}
		a.Files[k] = e
	}
	if v.Gone() {
		e.Hash, e.Removed, e.MTime = "", true, clock.Now().UnixNano()
	} else {
		changed := e.Hash != v.Hash
		e.Hash, e.Removed, e.MTime = v.Hash, false, v.MTime
		if !changed {
			s.save() // only touched: nothing to send
			s.mu.Unlock()
			return
		}
	}
	s.save()
	f := File{Account: account, Project: project, Name: name, Hash: e.Hash, MTime: e.MTime, Data: v.Data}
	var to []sending
	for _, p := range s.cfg.Peers() {
		if slices.Contains(p.Accounts, account) && e.AgreedWith(p.ID) != e.Hash {
			g := f
			g.Agreed = e.AgreedWith(p.ID)
			to = append(to, sending{p, g})
		}
	}
	s.mu.Unlock()
	for _, x := range to {
		s.spawn(func() { s.send(ctx, x.peer, x.file) })
	}
}

// sending is a file to send to a machine.
type sending struct {
	peer Peer
	file File
}

// send sends a file to a machine and acts on its answer: agreed, it records it; for keep and conflict it resolves
// alike, then tells the machine the outcome, which it then agrees on.
func (s *Syncer) send(ctx context.Context, p Peer, f File) {
	ans, err := s.cfg.Ask(ctx, p.ID, Request{Kind: KindFile, Machine: s.cfg.Machine, File: &f})
	if err != nil {
		return // the next index exchange sends it again
	}
	switch ans.Outcome {
	case OutSame, OutTake:
		s.mu.Lock()
		if e := s.store.Account(f.Account).Files[Key(f.Project, f.Name)]; e != nil {
			e.Agree(p.ID, f.Hash)
		}
		s.synced(f.Account, p.ID)
		s.save()
		s.mu.Unlock()
	case OutKeep, OutConflict:
		if ans.Theirs == nil {
			return
		}
		for _, x := range s.settle(p, f, *ans.Theirs) {
			s.send(ctx, x.peer, x.file)
		}
	}
}

// settle resolves, here, the file this machine sent (f) with the machine's own version (theirs) the way that
// machine resolved it, and writes the outcome; one already here (the same conflict, which that machine sent too,
// resolved alike) is agreed as it is; a file changed here otherwise since it was sent, or written here since the
// index last looked at it, is left to the next exchange, nothing written. It returns what to send that machine so
// it agrees on the outcome: the file as it now is, and the conflict file.
func (s *Syncer) settle(p Peer, f, theirs File) []sending {
	s.mu.Lock()
	defer s.mu.Unlock()
	folder := s.accounts[f.Account]
	if folder == "" {
		return nil
	}
	e := s.store.Account(f.Account).Files[Key(f.Project, f.Name)]
	if e == nil {
		return nil
	}
	if now, ok, err := readSettled(filepath.Join(memoryOf(folder, f.Project), f.Name), s.cfg.Machine); err != nil || !ok || now.Hash != e.Hash {
		return nil // written here since the index last looked at it, or being written: its own send follows
	}
	ours := Version{Hash: f.Hash, MTime: f.MTime, Data: f.Data, Machine: s.cfg.Machine}
	out := Resolve(f.Name, ours, Version{Hash: theirs.Hash, MTime: theirs.MTime, Data: theirs.Data, Machine: p.Machine}, f.Agreed)
	var conflict *File
	switch e.Hash {
	case f.Hash:
		var err error
		if conflict, err = s.apply(f.Account, folder, f.Project, f.Name, ours, out, p.Machine); err != nil {
			s.cfg.Log("memory: " + f.Account + "/" + Key(f.Project, f.Name) + " not written: " + err.Error())
			return nil
		}
	case out.File.Hash:
		if out.Loser != nil {
			var err error
			if conflict, err = s.keepLoser(f.Account, folder, f.Project, f.Name, *out.Loser, p.Machine); err != nil {
				s.cfg.Log("memory: " + f.Account + "/" + Key(f.Project, f.Name) + " not written: " + err.Error())
				return nil
			}
		}
	default:
		return nil // changed here since: the next exchange sends it
	}
	e = s.store.Account(f.Account).Files[Key(f.Project, f.Name)]
	e.Agree(p.ID, out.File.Hash)
	s.synced(f.Account, p.ID)
	s.save()
	back := []sending{{p, File{Account: f.Account, Project: f.Project, Name: f.Name, Hash: out.File.Hash, MTime: out.File.MTime, Agreed: out.File.Hash, Data: out.File.Data}}}
	if conflict != nil {
		back = append(back, sending{p, *conflict})
	}
	return back
}

// apply writes here the outcome of a resolution of a file whose version here is ours: first the version that lost,
// beside it, then the file, when it differs from ours; the index follows. A loser that cannot be kept stops it
// before the file is written, so that no version is lost: the file stays as it is here until the next exchange.
// It returns the conflict file, nil when none. The caller holds s.mu.
func (s *Syncer) apply(account, folder, project, name string, ours Version, out Outcome, with string) (*File, error) {
	var conflict *File
	if out.Loser != nil {
		var err error
		if conflict, err = s.keepLoser(account, folder, project, name, *out.Loser, with); err != nil {
			return nil, err
		}
	}
	if out.File.Hash != ours.Hash {
		if err := put(memoryOf(folder, project), name, out.File); err != nil {
			return nil, err
		}
		s.record(account, project, name, out.File)
	}
	return conflict, nil
}

// keepLoser keeps the losing version of a conflict on a file, the other machine with, beside the winner under
// conflictName: written and logged unless it is there already (the same conflict, resolved here before). It
// returns it as the file to send.
func (s *Syncer) keepLoser(account, folder, project, name string, loser Version, with string) (*File, error) {
	mem := memoryOf(folder, project)
	cname, there, err := conflictName(mem, name, loser)
	if err != nil {
		return nil, err
	}
	if !there {
		if err := put(mem, cname, loser); err != nil {
			return nil, err
		}
		s.record(account, project, cname, loser)
		s.cfg.Log("memory: " + account + "/" + Key(project, name) + " changed here and on " + with + ": the newer stays, the other is " + cname)
	}
	return &File{Account: account, Project: project, Name: cname, Hash: loser.Hash, MTime: loser.MTime, Data: loser.Data}, nil
}

// MaxConflicts is how many conflict files one machine's losing versions of a file may have beside it.
const MaxConflicts = 100

// conflictName is the name the losing version of a conflict on a file goes under, in its memory folder (mem), and
// whether it is there already: the first of ConflictName's names that is free or holds that version. A conflict
// file with other content (one not merged yet) is never written over. Machines with the same files give the same
// name. An error when a name is not one directly in the memory folder, cannot be looked at, or all MaxConflicts
// names are taken.
func conflictName(mem, name string, loser Version) (string, bool, error) {
	for n := 1; n <= MaxConflicts; n++ {
		c := ConflictName(name, loser.Machine, n)
		if !validPart(c) {
			return "", false, errPart // a machine name that would put it outside the memory folder
		}
		path := filepath.Join(mem, c)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return c, false, nil
		} else if err != nil {
			return "", false, err
		}
		if v, ok := readVersion(path, ""); ok && v.Hash == loser.Hash {
			return c, true, nil
		}
	}
	return "", false, errors.New(ConflictName(name, loser.Machine, 1) + " and its " + strconv.Itoa(MaxConflicts-1) + " numbered names are all taken")
}

// record makes the index say the file is that version. The caller holds s.mu.
func (s *Syncer) record(account, project, name string, v Version) {
	a := s.store.Account(account)
	k := Key(project, name)
	e := a.Files[k]
	if e == nil {
		e = &Entry{}
		a.Files[k] = e
	}
	e.Hash, e.MTime, e.Removed = v.Hash, v.MTime, v.Gone()
}

// synced records that the account just synced with that machine. The caller holds s.mu.
func (s *Syncer) synced(account, peer string) {
	a := s.store.Account(account)
	if a.Synced == nil {
		a.Synced = map[string]int64{}
	}
	a.Synced[peer] = clock.Unix()
}

// put writes a version of a file in a memory folder in one step (its content, then its modification time, under
// a temporary name in the project's folder, outside the memory folder, then renamed into it), or removes it; never
// over a file changed less than Quiet ago (errBusy).
func put(mem, name string, v Version) error {
	path := filepath.Join(mem, name)
	if st, err := os.Lstat(path); err == nil && recent(st) {
		return errBusy
	}
	if v.Gone() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(mem, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(mem), ".memsync-"+name+"."+strconv.Itoa(os.Getpid()))
	if err := os.WriteFile(tmp, v.Data, 0o644); err != nil {
		_ = os.Remove(tmp) // nothing to keep of a write that failed
		return err
	}
	at := time.Unix(0, v.MTime)
	if err := os.Chtimes(tmp, at, at); err != nil {
		_ = os.Remove(tmp) // nothing to keep of a write that failed
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp) // nothing to keep of a move that failed
		return err
	}
	return nil
}

// Handle answers another machine's request (from: its peer ID).
func (s *Syncer) Handle(ctx context.Context, from string, req Request) Answer {
	if !validPart(req.Machine) {
		return Answer{Text: "not a machine name: " + strconv.Quote(req.Machine)}
	}
	switch req.Kind {
	case KindFile:
		if req.File == nil {
			return Answer{Text: "no file"}
		}
		return s.received(from, req.Machine, *req.File)
	case KindIndex:
		ans, send := s.takeIndex(from, req.Machine, req.Index)
		for _, x := range send {
			s.spawn(func() { s.send(ctx, x.peer, x.file) })
		}
		return ans
	}
	return Answer{Text: "unknown request " + req.Kind}
}

// received resolves a file another machine sent with this machine's own and answers how: same and take are agreed
// here at once; keep and conflict answer this machine's own version, for that machine to resolve alike, and are
// agreed once it sends the outcome back.
func (s *Syncer) received(from, machine string, f File) Answer {
	if !validPart(f.Project) || !validPart(f.Name) || len(f.Data) > MaxSize {
		return Answer{Text: errPart.Error()}
	}
	if f.Hash != "" && HashOf(f.Data) != f.Hash {
		return Answer{Text: "its content is not its hash"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	folder := s.accounts[f.Account]
	if folder == "" || !fsx.IsDir(folder) {
		return Answer{OK: true, Outcome: OutSkip}
	}
	path := filepath.Join(memoryOf(folder, f.Project), f.Name)
	ours, ok, err := readSettled(path, s.cfg.Machine)
	if err != nil {
		return Answer{Text: f.Name + ": " + err.Error()}
	}
	if !ok {
		return Answer{Text: f.Name + " is not a file the sync carries here"}
	}
	if ours.Gone() {
		// A removal: when it was removed, now for one the watch has not seen yet.
		ours.MTime = clock.Now().UnixNano()
		if e := s.store.Account(f.Account).Files[Key(f.Project, f.Name)]; e != nil && e.Removed {
			ours.MTime = e.MTime
		}
	}
	theirs := Version{Hash: f.Hash, MTime: f.MTime, Data: f.Data, Machine: machine}
	out := Resolve(f.Name, ours, theirs, f.Agreed)
	ans := Answer{OK: true}
	switch out.Kind {
	case Same:
		ans.Outcome = OutSame
		if !ours.Gone() || s.store.Account(f.Account).Files[Key(f.Project, f.Name)] != nil {
			s.record(f.Account, f.Project, f.Name, ours)
			s.store.Account(f.Account).Files[Key(f.Project, f.Name)].Agree(from, ours.Hash)
		}
	case Take:
		ans.Outcome = OutTake
		if err := put(memoryOf(folder, f.Project), f.Name, theirs); err != nil {
			return Answer{Text: err.Error()}
		}
		s.record(f.Account, f.Project, f.Name, theirs)
		s.store.Account(f.Account).Files[Key(f.Project, f.Name)].Agree(from, theirs.Hash)
	case Keep, Conflict:
		ans.Outcome = OutKeep
		if out.Kind == Conflict {
			ans.Outcome = OutConflict
			if _, err := s.apply(f.Account, folder, f.Project, f.Name, ours, out, machine); err != nil {
				s.cfg.Log("memory: " + f.Account + "/" + Key(f.Project, f.Name) + " not written: " + err.Error())
				return Answer{Text: err.Error()}
			}
		}
		ans.Theirs = &File{Account: f.Account, Project: f.Project, Name: f.Name, Hash: ours.Hash, MTime: ours.MTime, Data: ours.Data}
	}
	s.store.Machines[from] = machine
	s.synced(f.Account, from)
	s.save()
	return ans
}

// shared are the accounts synced here that the machine has too.
func (s *Syncer) shared(p Peer) []string {
	var out []string
	for _, a := range p.Accounts {
		if s.accounts[a] != "" {
			out = append(out, a)
		}
	}
	slices.Sort(out)
	return out
}

// indexOf is the index of those accounts, as the exchange carries it. The caller holds s.mu.
func (s *Syncer) indexOf(accounts []string) map[string]map[string]Remote {
	out := map[string]map[string]Remote{}
	for _, a := range accounts {
		out[a] = s.store.Account(a).Summary()
	}
	return out
}

// takeIndex takes another machine's index (from, by its peer ID and name): it records what both have alike, and
// returns its own index of those accounts and what to send that machine.
func (s *Syncer) takeIndex(from, machine string, theirs map[string]map[string]Remote) (Answer, []sending) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := Peer{ID: from, Machine: machine}
	var accounts []string
	for a := range theirs {
		if s.accounts[a] != "" {
			accounts = append(accounts, a)
		}
	}
	slices.Sort(accounts)
	s.store.Machines[from] = machine
	send := s.compare(p, accounts, theirs)
	s.save()
	return Answer{OK: true, Index: s.indexOf(accounts)}, send
}

// compare records, for those accounts, the files both have alike as agreed with the machine, and returns the files
// to send it. The caller holds s.mu.
func (s *Syncer) compare(p Peer, accounts []string, theirs map[string]map[string]Remote) []sending {
	var send []sending
	for _, account := range accounts {
		a := s.store.Account(account)
		agree, keys := Exchange(a, theirs[account], p.ID)
		for k, h := range agree {
			a.Files[k].Agree(p.ID, h)
		}
		for _, k := range keys {
			e := a.Files[k]
			project, name := SplitKey(k)
			f := File{Account: account, Project: project, Name: name, Hash: e.Hash, MTime: e.MTime, Agreed: e.AgreedWith(p.ID)}
			if e.Hash != "" {
				v, ok, err := readSettled(filepath.Join(memoryOf(s.accounts[account], project), name), s.cfg.Machine)
				if err != nil || !ok || v.Hash != e.Hash {
					continue // changed meanwhile, or being written: its own send follows
				}
				f.Data = v.Data
			}
			send = append(send, sending{p, f})
		}
		s.synced(account, p.ID)
	}
	return send
}

// ExchangeWith exchanges the index of the accounts both machines share with that machine, and sends it what
// changed here since the last hash agreed with it; it does the same on its side.
func (s *Syncer) ExchangeWith(ctx context.Context, p Peer) {
	s.mu.Lock()
	accounts := s.shared(p)
	idx := s.indexOf(accounts)
	s.mu.Unlock()
	if len(accounts) == 0 {
		return
	}
	ans, err := s.cfg.Ask(ctx, p.ID, Request{Kind: KindIndex, Machine: s.cfg.Machine, Index: idx})
	if err != nil || !ans.OK {
		return // the next exchange tries again
	}
	s.mu.Lock()
	var both []string
	for _, a := range accounts {
		if _, ok := ans.Index[a]; ok {
			both = append(both, a)
		}
	}
	send := s.compare(p, both, ans.Index)
	s.save()
	s.mu.Unlock()
	for _, x := range send {
		s.send(ctx, x.peer, x.file)
	}
}

// Tick exchanges the index with each machine on or paused that just came up, and with each one every
// ExchangeEvery. The daemon calls it at each round of its presence.
func (s *Syncer) Tick(ctx context.Context) {
	now := clock.Now()
	peers := s.cfg.Peers()
	s.tickMu.Lock()
	up := map[string]bool{}
	var due []Peer
	for _, p := range peers {
		up[p.ID] = true
		if at, ok := s.lastEx[p.ID]; !ok || now.Sub(at) >= ExchangeEvery {
			s.lastEx[p.ID] = now
			due = append(due, p)
		}
	}
	for id := range s.lastEx {
		if !up[id] {
			delete(s.lastEx, id) // gone: exchanged with again as soon as it is back
		}
	}
	s.tickMu.Unlock()
	for _, p := range due {
		s.spawn(func() { s.ExchangeWith(ctx, p) })
	}
}
