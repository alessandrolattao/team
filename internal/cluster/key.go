// Package cluster is the network of the team's machines: one daemon per machine, every repository served by
// the same machines. Each machine has its own key, its peer ID on a list of the user's GitHub account (the
// members), a libp2p host that talks only to the members and only inside the LAN, and a presence it announces
// every 10 seconds: its load, its sessions, its checkouts. One of them, the one with the lowest peer ID among
// those on or paused, runs the scheduler, which places each workable issue on the least-loaded machine.
//
// The list of members and the LAN-only rule are the network layer's own protection: a machine accepts no
// connection from a peer that is not on the list, nor from an address outside its own LAN subnets.
package cluster

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
)

// LoadKey is the machine's ed25519 key in that file, made the first time (mode 0600, in a folder made when
// missing). Only its public part, the peer ID, ever leaves the machine.
func LoadKey(path string) (crypto.PrivKey, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		k, err := crypto.UnmarshalPrivateKey(b)
		if err != nil {
			return nil, fmt.Errorf("the key in %s cannot be read: %w", path, err)
		}
		if k.Type() != crypto.Ed25519 {
			return nil, fmt.Errorf("the key in %s is not an ed25519 key", path)
		}
		return k, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, err
	}
	b, err = crypto.MarshalPrivateKey(k)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Written whole under another name, then renamed: a daemon started beside this one never reads half a key,
	// and the one renamed last wins for both, since each reads the file again below.
	tmp := fmt.Sprintf("%s.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err == nil {
		_ = os.Remove(tmp) // another daemon made it meanwhile: its key is the machine's
	} else if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp) // the rename's error is the one to tell
		return nil, err
	}
	return LoadKey(path)
}

// PeerOf is the peer ID of a key, as the members list writes it.
func PeerOf(k crypto.PrivKey) (string, error) {
	id, err := peer.IDFromPrivateKey(k)
	if err != nil {
		return "", err
	}
	return id.String(), nil
}
