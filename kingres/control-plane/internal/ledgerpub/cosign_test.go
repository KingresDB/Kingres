// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerpub_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

func signedNote(t *testing.T) (note, text []byte) {
	t.Helper()
	signer, err := ledgerkeys.NewFileSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	var root ledgerlog.Hash
	root[0] = 1
	n, err := ledgerlog.SignCheckpoint(bg, ledgerlog.Checkpoint{Origin: "ledger.test/kingres/a/01", Size: 4, Root: root}, signer)
	if err != nil {
		t.Fatal(err)
	}
	txt, err := witness.NoteText(n)
	if err != nil {
		t.Fatal(err)
	}
	return n, txt
}

func cosig(t *testing.T, i int, text []byte, at int64) witness.Cosignature {
	t.Helper()
	seed := make([]byte, 32)
	seed[0], seed[1] = byte(i), byte(i>>8)+1
	c, err := witness.Sign(ed25519.NewKeyFromSeed(seed), "w"+strconv.Itoa(i), text, at)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestWithCosignaturesKeepsTheNoteAndAddsLinesInTheOrderOfTheNames(t *testing.T) {
	note, text := signedNote(t)
	if got := ledgerpub.WithCosignatures(note, nil); string(got) != string(note) {
		t.Fatal("a note without cosignatures changed")
	}
	cs := []witness.Cosignature{cosig(t, 3, text, 30), cosig(t, 1, text, 10), cosig(t, 2, text, 20)}
	out := ledgerpub.WithCosignatures(note, cs)
	if !strings.HasPrefix(string(out), string(note[:len(note)-1])) {
		t.Fatalf("the lines of the log are not kept first:\n%s", out)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	var names []string
	for _, l := range lines {
		if strings.HasPrefix(l, "— w") {
			names = append(names, strings.Fields(l)[1])
		}
	}
	if strings.Join(names, ",") != "w1,w2,w3" {
		t.Fatalf("%v", names)
	}
}

func TestWithCosignaturesDropsTheOldestBeyondTheRoomOfANote(t *testing.T) {
	note, text := signedNote(t)
	var cs []witness.Cosignature
	for i := 1; i <= 40; i++ {
		cs = append(cs, cosig(t, i, text, int64(1000+i)))
	}
	out := ledgerpub.WithCosignatures(note, cs)
	got := strings.Count(string(out), "— ")
	if got != 32 {
		t.Fatalf("%d lines, expected 32 (the log's own and 31 cosignatures)", got)
	}
	// the newest stay: w40 is in, w1 is out
	if !strings.Contains(string(out), "— w40 ") || strings.Contains(string(out), "— w1 ") {
		t.Fatal("the oldest cosignatures were not the ones dropped")
	}
}

func TestObjectServesTheCheckpointWithCosignaturesAndTheStoredNoteStays(t *testing.T) {
	f := memFixture(t)
	m := f.store.(*ledgerpub.MemStore)
	l := newLog(t, f, 1)
	size, root := grow(t, f, l, 0, 3)
	signer, _ := ledgerkeys.NewFileSigner(make([]byte, 32))
	var h ledgerlog.Hash
	copy(h[:], root)
	note, err := ledgerlog.SignCheckpoint(bg, ledgerlog.Checkpoint{Origin: l.Origin, Size: uint64(size), Root: h}, signer)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.PutCheckpoint(bg, f.term, ledgerpub.Checkpoint{LogID: l.ID, Size: size, Root: root, Note: note, SignedAt: time.Now()}, f.rev(), true, "ledger.test/kingres"); err != nil {
		t.Fatal(err)
	}
	text, _ := witness.NoteText(note)
	c := cosig(t, 1, text, 77)
	asked := 0
	m.Cosignatures = func(_ context.Context, logID, sz int64) ([]witness.Cosignature, error) {
		asked++
		if logID != l.ID || sz != size {
			t.Errorf("asked for %d at %d", logID, sz)
		}
		return []witness.Cosignature{c}, nil
	}
	o, err := m.Object(bg, l.Origin, "checkpoint")
	if err != nil || !strings.Contains(string(o.Data), "— w1 ") || !o.Mutable {
		t.Fatalf("%v %s", err, o.Data)
	}
	// the stored note is not changed
	cp, _ := m.LatestCheckpoint(bg, l.ID)
	if string(cp.Note) != string(note) {
		t.Fatal("the stored note changed")
	}
	// the source fails: the checkpoint is served as it was signed
	m.Cosignatures = func(context.Context, int64, int64) ([]witness.Cosignature, error) { return nil, errors.New("down") }
	o, err = m.Object(bg, l.Origin, "checkpoint")
	if err != nil || string(o.Data) != string(note) {
		t.Fatalf("%v", err)
	}
}
