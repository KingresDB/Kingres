// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerpub_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
)

func bundleFiles(t *testing.T, st ledgerpub.PGStore) map[string][]byte {
	t.Helper()
	var buf bytes.Buffer
	if _, err := st.WriteBundle(bg, "shop", ledgerpub.BundleRequest{}, "ledger.test/kingres", time.Now(), &buf); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string][]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = b
	}
}

// On a real database: the proof of the notary is served and put into a bundle beside the checkpoint of an aggregate log, for the newest size only.
func TestTheNotaryProofIsInTheBundleBesideTheCheckpoint(t *testing.T) {
	f, st, admin := pgFixture(t)
	if _, err := admin.Exec(bg, `UPDATE kingres_cp.ledger_cluster SET cluster_id = '\x0102030405060708090a0b0c0d0e0f100102030405060708090a0b0c0d0e0f10'`); err != nil {
		t.Fatal(err)
	}
	var id [32]byte
	id[0] = 9
	origin, err := ledgerlog.AggregateOrigin("ledger.test/kingres", id)
	if err != nil {
		t.Fatal(err)
	}
	row, err := st.CreateLog(bg, f.term, ledgerpub.LogRow{Kind: ledgerpub.KindAggregate, Database: "shop", Epoch: 1, Origin: origin})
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
	if err := st.PutCheckpoint(bg, f.term, ledgerpub.Checkpoint{LogID: row.ID, Size: size, Root: root, Note: note, SignedAt: time.Now()}, f.rev(), true, "ledger.test/kingres"); err != nil {
		t.Fatal(err)
	}
	logPath := origin[strings.LastIndex(origin, "/a/")+1:]

	if _, ok := bundleFiles(t, st)[logPath+"/notary-proof.json"]; ok {
		t.Fatal("a bundle without a proof source holds a proof")
	}
	proofs := map[int64][]byte{size - 1: []byte(`{"stale":true}`)}
	st.NotaryProofs = func(_ context.Context, logID, sz int64) ([]byte, bool, error) {
		p, ok := proofs[sz]
		return p, ok && logID == row.ID, nil
	}
	if _, ok := bundleFiles(t, st)[logPath+"/notary-proof.json"]; ok {
		t.Fatal("the proof of an older size went into the bundle beside a newer checkpoint")
	}
	proofs[size] = []byte(`{"format":"kingres-notary-proof/v1"}`)
	files := bundleFiles(t, st)
	if got := string(files[logPath+"/notary-proof.json"]); got != string(proofs[size]) {
		t.Fatalf("the proof in the bundle: %q (files: %d)", got, len(files))
	}
	if _, ok := files[logPath+"/checkpoint"]; !ok {
		t.Fatal("no checkpoint in the bundle")
	}
	o, err := st.Object(bg, origin, ledgerpub.NotaryProofFile)
	if err != nil || string(o.Data) != string(proofs[size]) {
		t.Fatalf("%+v %v", o, err)
	}
	// a source that fails is an error of the bundle, not a bundle without the proof
	st.NotaryProofs = func(context.Context, int64, int64) ([]byte, bool, error) { return nil, false, errors.New("down") }
	if _, err := st.WriteBundle(bg, "shop", ledgerpub.BundleRequest{}, "ledger.test/kingres", time.Now(), io.Discard); err == nil {
		t.Fatal("a bundle was written while the proof source failed")
	}
}
