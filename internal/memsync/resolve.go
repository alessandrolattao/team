// Package memsync keeps the Claude Code accounts' memory in sync between the machines of the cluster: every
// <account>/projects/*/memory/ folder of the default account and of the accounts in the accounts file, the files
// directly in it, up to 1 MiB each. A change is sent at once to the machines on or paused that have that account's
// folder; a machine that comes back gets what changed meanwhile, through the index both keep of what they agreed
// on. A file changed on both sides since then: the newer wins and the other stays beside it as
// <name>.conflict-<machine>.md, except MEMORY.md, whose lines merge.
package memsync

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// MaxSize is the largest file the sync carries.
const MaxSize = 1 << 20

// Index is the name of the memory's index file, whose lines merge instead of being in conflict.
const Index = "MEMORY.md"

// Version is a file as one machine has it: its sha256 ("" when it is not there: removed or never written), its
// modification time (of the removal for one removed), its content, and the machine it is on.
type Version struct {
	Hash    string
	MTime   int64 // unix nanoseconds
	Data    []byte
	Machine string
}

// Gone tells whether the version is a file that is not there.
func (v Version) Gone() bool { return v.Hash == "" }

// HashOf is the sha256 of a content, as the index writes it.
func HashOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// The ways a version received meets this machine's own.
const (
	Same     = iota // both alike: nothing to write, both agree on it
	Take            // this machine has not changed it since the last hash agreed: the one received is written
	Keep            // the one received is the one agreed, this machine changed it since: the other machine takes ours
	Conflict        // changed on both sides since the last hash agreed
)

// Outcome is what a version received leads to on this machine: how it meets ours, the file's version as it is
// now to be on both machines, and for a conflict the version that lost, to be written beside it under the name
// ConflictName gives (nil when none is: MEMORY.md, or a removal that lost).
type Outcome struct {
	Kind  int
	File  Version
	Loser *Version
}

// Resolve meets this machine's version of a file (named name) with the one another machine sent, given the last
// hash both agreed on (base). Both machines resolve alike, so each gets the same file and the same conflict file:
//
//   - alike: Same;
//   - ours is the one agreed: Take theirs; theirs is the one agreed: Keep ours;
//   - otherwise a conflict: the newer modification time wins (the higher hash for the same time, so both machines
//     choose alike) and the other is the loser, kept beside it unless it is a removal; MEMORY.md is never in
//     conflict: its file is the newer's lines in their order, then the other's lines it lacks.
func Resolve(name string, ours, theirs Version, base string) Outcome {
	switch {
	case ours.Hash == theirs.Hash:
		return Outcome{Kind: Same, File: ours}
	case ours.Hash == base:
		return Outcome{Kind: Take, File: theirs}
	case theirs.Hash == base:
		return Outcome{Kind: Keep, File: ours}
	}
	newer, older := ours, theirs
	if older.MTime > newer.MTime || (older.MTime == newer.MTime && older.Hash > newer.Hash) {
		newer, older = older, newer
	}
	if name == Index {
		merged := MergeLines(newer.Data, older.Data)
		h := HashOf(merged)
		switch h {
		case newer.Hash:
			return Outcome{Kind: Conflict, File: newer}
		case older.Hash:
			return Outcome{Kind: Conflict, File: older}
		default:
			return Outcome{Kind: Conflict, File: Version{Hash: h, MTime: newer.MTime, Data: merged, Machine: newer.Machine}}
		}
	}
	out := Outcome{Kind: Conflict, File: newer}
	if !older.Gone() {
		out.Loser = &older
	}
	return out
}

// MergeLines is newer as it is, then the lines of older it lacks, in their order, each once and ended by a
// newline.
func MergeLines(newer, older []byte) []byte {
	have := map[string]bool{}
	for _, l := range lines(newer) {
		have[l] = true
	}
	var out bytes.Buffer
	out.Write(newer)
	for _, l := range lines(older) {
		if have[l] {
			continue
		}
		if out.Len() > 0 && !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
			out.WriteByte('\n')
		}
		have[l] = true
		out.WriteString(l)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

// lines are the lines of a text, without the empty one after its last newline.
func lines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// ConflictName is the n-th name of a file that lost a conflict, beside the winner: <name>.conflict-<machine>.md
// for the first, <name>.conflict-<machine>.<n>.md from the second on; the name without its .md, the machine the
// losing version was on.
func ConflictName(name, machine string, n int) string {
	c := strings.TrimSuffix(name, ".md") + ".conflict-" + machine
	if n > 1 {
		c += "." + strconv.Itoa(n)
	}
	return c + ".md"
}
