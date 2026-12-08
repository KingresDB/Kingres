// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerpub_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
)

// The registration proof of the notary is served beside the checkpoint it belongs to, only for an aggregate log, only for the size of the newest
// checkpoint, and never changes the note.
func TestTheNotaryProofIsServedOnlyWithItsCheckpoint(t *testing.T) {
	f := memFixture(t)
	m := f.store.(*ledgerpub.MemStore)
	var id [32]byte
	id[0] = 9
	origin, err := ledgerlog.AggregateOrigin("ledger.test/kingres", id)
	if err != nil {
		t.Fatal(err)
	}
	row, err := m.CreateLog(bg, f.term, ledgerpub.LogRow{Kind: ledgerpub.KindAggregate, Database: "shop", Epoch: 1, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	size, root := grow(t, f, row, 0, 3)
	signer, _ := ledgerkeys.NewFileSigner(make([]byte, 32))
	var h ledgerlog.Hash
	copy(h[:], root)
	note, err := ledgerlog.SignCheckpoint(bg, ledgerlog.Checkpoint{Origin: origin, Size: uint64(size), Root: h}, signer)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.PutCheckpoint(bg, f.term, ledgerpub.Checkpoint{LogID: row.ID, Size: size, Root: root, Note: note, SignedAt: time.Now()}, f.rev(), true, "ledger.test/kingres"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Object(bg, origin, ledgerpub.NotaryProofFile); !errors.Is(err, ledgerpub.ErrNotFound) {
		t.Fatalf("without a source: %v", err)
	}
	proofs := map[int64][]byte{}
	m.NotaryProofs = func(_ context.Context, logID, sz int64) ([]byte, bool, error) {
		p, ok := proofs[sz]
		if logID != row.ID {
			t.Errorf("asked for log %d", logID)
		}
		return p, ok, nil
	}
	if _, err := m.Object(bg, origin, ledgerpub.NotaryProofFile); !errors.Is(err, ledgerpub.ErrNotFound) {
		t.Fatalf("a source with no proof: %v", err)
	}
	proofs[size-1] = []byte(`{"old":true}`) // the proof of an older head is not the proof of this one
	if _, err := m.Object(bg, origin, ledgerpub.NotaryProofFile); !errors.Is(err, ledgerpub.ErrNotFound) {
		t.Fatalf("a proof of another size was served: %v", err)
	}
	proofs[size] = []byte(`{"format":"kingres-notary-proof/v1"}`)
	o, err := m.Object(bg, origin, ledgerpub.NotaryProofFile)
	if err != nil || string(o.Data) != string(proofs[size]) || !o.Mutable || !strings.HasPrefix(o.ContentType, "application/json") {
		t.Fatalf("%+v %v", o, err)
	}
	if cp, _ := m.LatestCheckpoint(bg, row.ID); string(cp.Note) != string(note) {
		t.Fatal("the stored note changed")
	}
	// a path of a publication, and a chain log serves none
	if lp, err := ledgerpub.ParsePath("a/" + strings.Repeat("ab", 32) + "/" + ledgerpub.NotaryProofFile); err != nil || lp.Rest != ledgerpub.NotaryProofFile {
		t.Fatalf("%+v %v", lp, err)
	}
	chain := newLog(t, f, 1)
	if _, err := m.Object(bg, chain.Origin, ledgerpub.NotaryProofFile); !errors.Is(err, ledgerpub.ErrNotFound) {
		t.Fatalf("a chain log: %v", err)
	}
}
