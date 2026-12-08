// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerpub_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
)

func TestClosingNoteParsing(t *testing.T) {
	note := []byte("text\n\n— sig\n")
	b64 := base64.StdEncoding.EncodeToString(note)
	root := base64.StdEncoding.EncodeToString(make([]byte, 32))
	good := ledgerpub.ClosedAggregatePrefix + "o.example/a/1 5 " + root + " " + b64
	if got, ok := ledgerpub.ClosingNote(good); !ok || string(got) != string(note) {
		t.Fatalf("%q %v", got, ok)
	}
	for _, bad := range []string{"", "retired: other", ledgerpub.ClosedAggregatePrefix + "o 5 " + root, ledgerpub.ClosedAggregatePrefix + "o 5 " + root + " ***", ledgerpub.ClosedAggregatePrefix + "o 5 " + root + " "} {
		if _, ok := ledgerpub.ClosingNote(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

// N5: the closed aggregate log serves its signed closing statement beside its checkpoint; an open log and a chain log serve none.
func TestAClosedAggregateLogServesItsClosingStatement(t *testing.T) {
	f := memFixture(t)
	var id [32]byte
	id[0] = 9
	origin, err := ledgerlog.AggregateOrigin("ledger.test/kingres", id)
	if err != nil {
		t.Fatal(err)
	}
	row, err := f.store.CreateLog(bg, f.term, ledgerpub.LogRow{Kind: ledgerpub.KindAggregate, Database: "shop", Epoch: 1, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Object(bg, origin, ledgerpub.EpochClosingFile); !errors.Is(err, ledgerpub.ErrNotFound) {
		t.Fatalf("an open log: %v", err)
	}
	note := []byte("kingres-epoch-closed/v1\nx\n")
	detail := ledgerpub.ClosedAggregatePrefix + origin + " 5 " + base64.StdEncoding.EncodeToString(make([]byte, 32)) + " " + base64.StdEncoding.EncodeToString(note)
	if err := f.store.SetState(bg, f.term, row.ID, ledgerpub.StateClosed, detail); err != nil {
		t.Fatal(err)
	}
	o, err := f.store.Object(bg, origin, ledgerpub.EpochClosingFile)
	if err != nil || string(o.Data) != string(note) || o.Mutable || !strings.HasPrefix(o.ContentType, "text/plain") {
		t.Fatalf("%+v %v", o, err)
	}
	// a closed log whose detail has no statement (closed by an older version)
	if err := f.store.SetState(bg, f.term, row.ID, ledgerpub.StateClosed, ledgerpub.ClosedAggregatePrefix+origin+" 5 "+base64.StdEncoding.EncodeToString(make([]byte, 32))); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Object(bg, origin, ledgerpub.EpochClosingFile); !errors.Is(err, ledgerpub.ErrNotFound) {
		t.Fatalf("a closed log without a statement: %v", err)
	}
}

func TestTheClosingFileIsAPathOfAPublication(t *testing.T) {
	lp, err := ledgerpub.ParsePath("a/" + strings.Repeat("ab", 32) + "/" + ledgerpub.EpochClosingFile)
	if err != nil || lp.Rest != ledgerpub.EpochClosingFile {
		t.Fatalf("%+v %v", lp, err)
	}
}
