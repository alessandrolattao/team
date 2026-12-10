package cluster

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/alessandrolattao/team/internal/proc"
)

// The list of the cluster's members is a secret gist of the user's GitHub account, read and written through the
// gh already logged in: its description GistDescription, one file GistFile holding
//
//	[{"machine": "<name>", "peer": "<peer id>"}]
//
// Only public keys go there: a peer ID is the public part of a machine's key.
const (
	GistDescription = "team cluster"
	GistFile        = "members.json"
)

// Member is one machine of the list.
type Member struct {
	Machine string `json:"machine"`
	Peer    string `json:"peer"`
}

// API is a call of GitHub's REST API through gh (gh api <args>), as gh.Rest makes it: its output, or its error
// and no output when it fails.
type API func(args ...string) proc.Result

// errGitHub is a call of gh that failed, with what gh said.
func errGitHub(r proc.Result) error {
	first, _, _ := strings.Cut(strings.TrimSpace(r.Stderr), "\n")
	if first == "" {
		first = "gh failed"
	}
	return errors.New(first)
}

// FindGist is the id of the members' gist, the oldest one when there are several; "" when there is none.
func FindGist(api API) (string, error) {
	r := api("--paginate", "gists?per_page=100", "--jq", `.[] | select(.description == "`+GistDescription+`") | [.created_at, .id] | @tsv`)
	if !r.OK() {
		return "", errGitHub(r)
	}
	var found [][2]string
	for l := range strings.SplitSeq(strings.TrimSpace(r.Stdout), "\n") {
		at, id, ok := strings.Cut(l, "\t")
		if ok && id != "" {
			found = append(found, [2]string{at, id})
		}
	}
	if len(found) == 0 {
		return "", nil
	}
	slices.SortStableFunc(found, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	return found[0][1], nil
}

// ReadMembers is the members' gist and its list: no gist and no members when there is none yet.
func ReadMembers(api API) (string, []Member, error) {
	id, err := FindGist(api)
	if err != nil || id == "" {
		return "", nil, err
	}
	r := api("gists/"+id, "--jq", `.files["`+GistFile+`"].content // ""`)
	if !r.OK() {
		return "", nil, errGitHub(r)
	}
	members, err := ParseMembers(r.Stdout)
	return id, members, err
}

// ParseMembers reads a members list; an empty one is no member.
func ParseMembers(text string) ([]Member, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var members []Member
	if err := json.Unmarshal([]byte(text), &members); err != nil {
		return nil, errors.New(GistFile + " of the gist " + GistDescription + " is not a list of members: " + err.Error())
	}
	return members, nil
}

// writeMembers writes the list to the gist, making the gist (secret) when there is none.
func writeMembers(api API, id string, members []Member) error {
	if members == nil {
		members = []Member{}
	}
	b, err := json.MarshalIndent(members, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "members.")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }() // a temporary file: nothing to do when it is already gone
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close() // the write's error is the one to tell
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	content := "files[" + GistFile + "][content]=@" + name
	var r proc.Result
	if id == "" {
		r = api("gists", "-X", "POST", "-f", "description="+GistDescription, "-F", "public=false", "-F", content)
	} else {
		r = api("gists/"+id, "-X", "PATCH", "-F", content)
	}
	if !r.OK() {
		return errGitHub(r)
	}
	return nil
}

// AddMember adds the machine to the list when it is not there, in place of an entry of the same machine with another
// peer ID (a key made again). Another machine may write the list at the same moment, and the later write wins:
// the list is read again after the write, and written again, up to 3 times, until it has the entry.
func AddMember(api API, me Member) error {
	for range 3 {
		id, members, err := ReadMembers(api)
		if err != nil {
			return err
		}
		if slices.Contains(members, me) {
			return nil
		}
		members = slices.DeleteFunc(members, func(m Member) bool { return m.Machine == me.Machine || m.Peer == me.Peer })
		if err := writeMembers(api, id, append(members, me)); err != nil {
			return err
		}
	}
	_, members, err := ReadMembers(api)
	if err != nil {
		return err
	}
	if !slices.Contains(members, me) {
		return errors.New("the list " + GistDescription + " keeps losing this machine's entry: another machine writes it at the same time")
	}
	return nil
}

// RemoveMember takes the machine out of the list; false when it was not on it.
func RemoveMember(api API, machine string) (bool, error) {
	id, members, err := ReadMembers(api)
	if err != nil || id == "" {
		return false, err
	}
	left := slices.DeleteFunc(slices.Clone(members), func(m Member) bool { return m.Machine == machine })
	if len(left) == len(members) {
		return false, nil
	}
	return true, writeMembers(api, id, left)
}
