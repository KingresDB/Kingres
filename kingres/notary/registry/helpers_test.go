// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package registry

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strconv"
	"testing"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// tlog is a test log: a key, an origin and leaves. It can sign a checkpoint of any prefix and build consistency proofs.
type tlog struct {
	origin string
	priv   ed25519.PrivateKey
	pub    ed25519.PublicKey
	tag    string
	leaves []Hash
}

func newLog(t testing.TB, origin, tag string) *tlog {
	seed := sha256.Sum256([]byte("key of " + origin))
	priv := ed25519.NewKeyFromSeed(seed[:])
	return &tlog{origin: origin, priv: priv, pub: priv.Public().(ed25519.PublicKey), tag: tag}
}

// fork is a log with the same key and origin and the same first `keep` leaves, then other leaves.
func (l *tlog) fork(keep int, tag string) *tlog {
	f := &tlog{origin: l.origin, priv: l.priv, pub: l.pub, tag: tag}
	f.leaves = append(f.leaves, l.leaves[:keep]...)
	return f
}

func (l *tlog) grow(n int) {
	for i := 0; i < n; i++ {
		l.leaves = append(l.leaves, LeafHash([]byte(fmt.Sprintf("%s/%s/%d", l.origin, l.tag, len(l.leaves)))))
	}
}

func (l *tlog) config() LogConfig {
	return LogConfig{Origin: l.origin, Keys: []string{base64.StdEncoding.EncodeToString(l.pub)}}
}

func (l *tlog) text(size int, ext ...string) []byte {
	root := Root(l.leaves[:size])
	s := l.origin + "\n" + strconv.Itoa(size) + "\n" + base64.StdEncoding.EncodeToString(root[:]) + "\n"
	for _, e := range ext {
		s += e + "\n"
	}
	return []byte(s)
}

func (l *tlog) note(size int, ext ...string) []byte {
	return witness.SignNote(l.priv, l.origin, l.text(size, ext...))
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// submit is the transaction that moves the registered head from old to size.
func (l *tlog) submit(t testing.TB, old, size int, ext ...string) []byte {
	var p []Hash
	if old <= size {
		var err error
		if p, err = ConsistencyProof(old, l.leaves[:size]); err != nil {
			t.Fatal(err)
		}
	}
	return Tx{Kind: "submit", Old: uint64(old), Proof: EncodeProof(p), Note: b64(l.note(size, ext...))}.Encode()
}

func (l *tlog) badProofSubmit(old, size int, ext ...string) []byte {
	return Tx{Kind: "submit", Old: uint64(old), Proof: EncodeProof([]Hash{{1}, {2}}), Note: b64(l.note(size, ext...))}.Encode()
}

func (l *tlog) report(notes ...[]byte) []byte {
	var ns []string
	for _, n := range notes {
		ns = append(ns, b64(n))
	}
	return Tx{Kind: "report", Report: &Report{Type: "equivocation", Notes: ns}}.Encode()
}

func (l *tlog) refusalReport(old, size int) []byte {
	return Tx{Kind: "report", Report: &Report{Type: "refusal", Old: uint64(old), Proof: EncodeProof([]Hash{{1}, {2}}), Note: b64(l.note(size))}}.Encode()
}

func (l *tlog) closing(size, epoch int, newOrigin string, priv ed25519.PrivateKey) []byte {
	c := witness.Closing{Old: l.origin, Size: uint64(size), Root: Root(l.leaves[:size]), New: newOrigin, Epoch: epoch}
	return Tx{Kind: "close", Note: b64(witness.SignNote(priv, l.origin, []byte(c.Text())))}.Encode()
}

func mustNew(t testing.TB, g Genesis) *Registry {
	r, err := New(g)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func expectOK(t testing.TB, r *Registry, h int64, tx []byte, kind string) {
	t.Helper()
	res := r.Apply(h, tx)
	if !res.OK() || res.Kind != kind {
		t.Fatalf("expected success %q, got %+v", kind, res)
	}
}

func expectCode(t testing.TB, r *Registry, tx []byte, code uint32) Result {
	t.Helper()
	before := r.StateHash()
	if c := r.Check(tx); c.Code != code {
		t.Fatalf("Check: expected code %d, got %+v", code, c)
	}
	res := r.Apply(1, tx)
	if res.Code != code {
		t.Fatalf("expected code %d, got %+v", code, res)
	}
	if r.StateHash() != before {
		t.Fatal("a refused transaction changed the state")
	}
	return res
}
