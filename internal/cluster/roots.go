package cluster

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// A repository is checked out at the same path on every machine, so that a Claude account's memory of it is the
// same folder everywhere: the path of its main checkout that the machines announce (RepoLoad.Root), a tech lead's
// first. A machine without the repository there gets none of its issues until the user clones it there, with the
// command that gives its workspace trust (TrustCommand).

// Kept is the path of a repository's main checkout a daemon keeps: the last one announced, a tech lead's first.
type Kept struct {
	Root     string `json:"root"`
	TechLead bool   `json:"tech_lead,omitempty"`
}

// Keep updates the paths kept (by <owner>/<name>) with what the machines announced, the presence heard last
// counting last: a path a tech lead's machine announces replaces any other; another one replaces only one that is
// not a tech lead's.
func Keep(kept map[string]Kept, heard []Seen) {
	byTime := slices.Clone(heard)
	slices.SortStableFunc(byTime, func(a, b Seen) int { return a.At.Compare(b.At) })
	for _, s := range byTime {
		for _, r := range s.Repos {
			if r.Root == "" || !filepath.IsAbs(r.Root) {
				continue
			}
			if was, ok := kept[r.Repo]; !ok || r.TechLead || !was.TechLead {
				kept[r.Repo] = Kept{Root: r.Root, TechLead: r.TechLead}
			}
		}
	}
}

// Roots are the paths kept, by <owner>/<name>, as Place takes them.
func Roots(kept map[string]Kept) map[string]string {
	out := make(map[string]string, len(kept))
	for repo, k := range kept {
		out[repo] = k.Root
	}
	return out
}

// writeOK is access(2)'s W_OK.
const writeOK = 2

// writable tells whether this process may create files in the folder.
func writable(dir string) bool { return syscall.Access(dir, writeOK) == nil }

// Hostable tells whether this machine can host a repository at that path, and why not: a checkout there, or a
// path it can create (an empty folder it may write in, or none yet under a nearest existing folder it may write
// in).
func Hostable(root string) (bool, string) {
	if !filepath.IsAbs(root) {
		return false, root + " is not an absolute path"
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		return true, ""
	}
	if st, err := os.Stat(root); err == nil {
		entries, rerr := os.ReadDir(root)
		switch {
		case !st.IsDir():
			return false, root + " is not a folder"
		case rerr != nil || len(entries) > 0:
			return false, root + " is there and is not a checkout"
		case !writable(root):
			return false, root + " cannot be written"
		}
		return true, ""
	}
	for p := filepath.Dir(root); ; p = filepath.Dir(p) {
		if st, err := os.Stat(p); err == nil {
			if !st.IsDir() {
				return false, root + " cannot be created: " + p + " is not a folder"
			}
			if !writable(p) {
				return false, root + " cannot be created: " + p + " cannot be written"
			}
			return true, ""
		}
		if p == filepath.Dir(p) {
			return false, root + " cannot be created"
		}
	}
}
