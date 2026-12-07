// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package testutil is what the tests of the witness share: a reference Merkle tree written from RFC 9162 only, a log signer, and
// configuration helpers. It is used by tests only.
package testutil

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
	"github.com/KingresDB/Kingres/kingres/witness/internal/config"
)

// Hash is a node of the tree.
type Hash = [32]byte

func h2(prefix byte, parts ...[]byte) Hash {
	h := sha256.New()
	h.Write([]byte{prefix})
	for _, p := range parts {
		h.Write(p)
	}
	var out Hash
	h.Sum(out[:0])
	return out
}

// Tree is a log of n leaves named by a tag.
type Tree struct{ Leaves []Hash }

// NewTree makes a tree; trees of different tags share no leaf.
func NewTree(n int, tag string) *Tree {
	t := &Tree{}
	for i := 0; i < n; i++ {
		t.Leaves = append(t.Leaves, h2(0, []byte(tag+strconv.Itoa(i))))
	}
	return t
}

func mth(l []Hash) Hash {
	switch len(l) {
	case 0:
		return sha256.Sum256(nil)
	case 1:
		return l[0]
	}
	k := 1
	for k*2 < len(l) {
		k *= 2
	}
	a, b := mth(l[:k]), mth(l[k:])
	return h2(1, a[:], b[:])
}

func sub(m int, l []Hash, b bool) []Hash {
	if m == len(l) {
		if b {
			return nil
		}
		return []Hash{mth(l)}
	}
	k := 1
	for k*2 < len(l) {
		k *= 2
	}
	if m <= k {
		return append(sub(m, l[:k], b), mth(l[k:]))
	}
	return append(sub(m-k, l[k:], false), mth(l[:k]))
}

// Root is the root of the first n leaves.
func (t *Tree) Root(n int) Hash { return mth(t.Leaves[:n]) }

// Proof is the consistency proof from m to n leaves (empty when m is 0 or at least n).
func (t *Tree) Proof(m, n int) []Hash {
	if m == 0 || m >= n {
		return nil
	}
	return sub(m, t.Leaves[:n], true)
}

// Key is a deterministic key from a byte.
func Key(b byte) ed25519.PrivateKey {
	s := make([]byte, ed25519.SeedSize)
	for i := range s {
		s[i] = b
	}
	return ed25519.NewKeyFromSeed(s)
}

// Note is a checkpoint signed by the log key under the origin.
func Note(priv ed25519.PrivateKey, origin string, size int, root Hash, ext ...string) []byte {
	s := origin + "\n" + strconv.Itoa(size) + "\n" + base64.StdEncoding.EncodeToString(root[:]) + "\n"
	for _, e := range ext {
		s += e + "\n"
	}
	return witness.SignNote(priv, origin, []byte(s))
}

// Config is a configuration of a witness that follows the logs, with the log key of every log given.
func Config(name, stateDir, keyFile string, logKey ed25519.PrivateKey, epochs bool, origins ...string) *config.Config {
	c := &config.Config{Name: name, Listen: "127.0.0.1:0", KeyFile: keyFile, StateDir: stateDir, EvidenceMaxBytes: 1 << 20,
		Rate: config.Rate{PerIPPerMinute: 100000, PerOriginPerMinute: 100000, CloseLogPerHour: 100000, CloseLogPerDay: 100000}}
	for _, o := range origins {
		l := config.Log{Origin: o, Epochs: epochs, Keys: []string{base64.StdEncoding.EncodeToString(logKey.Public().(ed25519.PublicKey))}}
		if epochs {
			l.Successors = []string{o + "/e2", o + "/e2b"}
		}
		c.Logs = append(c.Logs, l)
	}
	return c
}
