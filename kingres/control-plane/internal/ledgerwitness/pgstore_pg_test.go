// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// pgEnv is a system database with every embedded migration applied (so the placeholder migration 0980 too), a PGStore on one service
// connection and the term of the first leader. It needs a real PostgreSQL; the tests skip without KINGRES_PG_BIN.
func pgEnv(t *testing.T) (PGStore, scheduler.Term, *pgx.Conn) {
	t.Helper()
	in := pgtest.Start(t, nil)
	if _, err := in.Connect(t, "postgres").Exec(bg, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	c := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(bg, c); err != nil {
		t.Fatal(err)
	}
	term, err := scheduler.BumpTerm(bg, c)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex // one connection: the store's calls are serialised, as the leader's service connection is
	return PGStore{Sys: func(ctx context.Context, f func(*pgx.Conn) error) error {
		mu.Lock()
		defer mu.Unlock()
		return f(c)
	}}, term, c
}

func TestPGStoreFollowsTheRulesOfTheMemoryStore(t *testing.T) {
	s, term, c := pgEnv(t)
	other := term + 1
	a, err := s.Create(bg, term, Row{Name: "a", SubmissionURL: "https://a.example", VKey: strings.Repeat("k", 24) + "a", CreatedBy: "x", Enabled: true})
	if err != nil || a.Revision != 1 || a.EnabledSince == nil {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := s.Create(bg, term, Row{Name: "a", SubmissionURL: "https://a.example", VKey: strings.Repeat("k", 24) + "b", CreatedBy: "x"}); !errors.Is(err, ErrExists) {
		t.Errorf("a name in use: %v", err)
	}
	if _, err := s.Create(bg, term, Row{Name: "b", SubmissionURL: "https://a.example", VKey: strings.Repeat("k", 24) + "a", CreatedBy: "x"}); !errors.Is(err, ErrExists) {
		t.Errorf("a key in use: %v", err)
	}
	// the term guard: nothing of a deposed or wrong term is written
	for kind, f := range map[string]func() error{
		"create": func() error {
			_, err := s.Create(bg, other, Row{Name: "c", SubmissionURL: "https://c.example", VKey: strings.Repeat("k", 24) + "c", CreatedBy: "x"})
			return err
		},
		"settings": func() error { return s.SetSettings(bg, other, DefaultSettings()) },
		"cosignature": func() error {
			return s.PutCosignature(bg, other, Cosignature{WitnessID: a.ID, LogID: 1, Size: 1, Sig: make([]byte, 64)}, State{WitnessID: a.ID, LogID: 1}, 1)
		},
		"state":  func() error { return s.PutState(bg, other, State{WitnessID: a.ID, LogID: 1}, 1) },
		"delete": func() error { return s.Delete(bg, other, a.ID) },
		"update": func() error { _, err := s.Update(bg, other, a, 1); return err },
	} {
		if err := f(); !errors.Is(err, scheduler.ErrDeposed) {
			t.Errorf("%s under another term: %v", kind, err)
		}
	}
	if rows, _ := s.Witnesses(bg); len(rows) != 1 {
		t.Errorf("a refused write left rows: %+v", rows)
	}

	// update: the revision rule, the name rule, the key never changes
	a2 := a
	a2.Name, a2.Enabled = "a2", false
	a2.VKey = "must-not-change-the-key-xx"
	up, err := s.Update(bg, term, a2, 1)
	if err != nil || up.Revision != 2 || up.Name != "a2" || up.Enabled || up.EnabledSince != nil || up.VKey != a.VKey {
		t.Fatalf("update: %+v %v", up, err)
	}
	if _, err := s.Update(bg, term, a2, 1); !errors.Is(err, ErrConflict) {
		t.Errorf("an old revision: %v", err)
	}
	if _, err := s.Update(bg, term, Row{ID: 999, Name: "z"}, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown id: %v", err)
	}
	b, err := s.Create(bg, term, Row{Name: "b", SubmissionURL: "https://b.example", VKey: strings.Repeat("k", 24) + "b", CreatedBy: "x"})
	if err != nil {
		t.Fatal(err)
	}
	b2 := b
	b2.Name = "a2"
	if _, err := s.Update(bg, term, b2, b.Revision); !errors.Is(err, ErrExists) {
		t.Errorf("a name in use on update: %v", err)
	}

	// settings round trip, and the ranges of the migration
	set := Settings{Threshold: 2, MaxAgeSeconds: 3600, MaxSkewSeconds: 60, AssumedColluding: 1}
	if err := s.SetSettings(bg, term, set); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Settings(bg); err != nil || got != set {
		t.Fatalf("settings: %+v %v", got, err)
	}
	if err := s.SetSettings(bg, term, Settings{Threshold: 29, MaxAgeSeconds: 3600, MaxSkewSeconds: 60}); err == nil {
		t.Error("a threshold above 28 was accepted by the migration's check")
	}

	// a result for an old revision is dropped; an older time does not replace a newer one
	cs := Cosignature{WitnessID: a.ID, LogID: 1, Size: 5, Name: "n", KeyID: 4294967295, Time: 100, Sig: bytes.Repeat([]byte{7}, 64)}
	st := State{WitnessID: a.ID, LogID: 1, CosignedSize: 5, CosignedAt: 100}
	if err := s.PutCosignature(bg, term, cs, st, 1); !errors.Is(err, ErrConflict) { // the row is at revision 2 after the update
		t.Errorf("a stale revision: %v", err)
	}
	if got, _ := s.Cosignatures(bg, 1, 5); len(got) != 0 {
		t.Fatalf("a refused result left a cosignature: %+v", got)
	}
	if err := s.PutCosignature(bg, term, cs, st, 2); err != nil {
		t.Fatal(err)
	}
	older := cs
	older.Time = 50
	if err := s.PutCosignature(bg, term, older, st, 2); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Cosignatures(bg, 1, 5)
	if len(got) != 1 || got[0].Time != 100 || got[0].KeyID != 4294967295 || !bytes.Equal(got[0].Sig, cs.Sig) {
		t.Fatalf("%+v", got)
	}
	newer := cs
	newer.Time = 200
	if err := s.PutCosignature(bg, term, newer, st, 2); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.Cosignatures(bg, 1, 5); len(got) != 1 || got[0].Time != 200 {
		t.Fatalf("%+v", got)
	}
	// a signature of the wrong length never reaches the table
	bad := cs
	bad.Size, bad.Sig = 6, make([]byte, 63)
	if err := s.PutCosignature(bg, term, bad, st, 2); err == nil {
		t.Error("a 63 byte signature was stored")
	}
	if err := s.PutState(bg, term, State{WitnessID: a.ID, LogID: 2, Refused: true, Refusal: "fork", Evidence: "fork"}, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.PutState(bg, term, State{WitnessID: a.ID, LogID: 3, Evidence: "other"}, 2); err == nil {
		t.Error("an evidence value outside the list was stored")
	}
	if sts, _ := s.States(bg); len(sts) != 2 || sts[1].Evidence != "fork" || !sts[1].Refused {
		t.Fatalf("%+v", sts)
	}

	// the delete cascades to the cosignatures and the states, and a result for a deleted witness is ErrNotFound
	if err := s.Delete(bg, term, a.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := c.QueryRow(bg, `SELECT (SELECT count(*) FROM kingres_cp.ledger_cosignature) + (SELECT count(*) FROM kingres_cp.ledger_witness_state)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows left after the delete: %d %v", n, err)
	}
	if err := s.PutState(bg, term, State{WitnessID: a.ID, LogID: 1}, 2); !errors.Is(err, ErrNotFound) {
		t.Errorf("a result for a deleted witness: %v", err)
	}
	if err := s.Delete(bg, term, a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a second delete: %v", err)
	}
}

// The guard must be part of the same transaction as the write: a write that fails after the guard leaves nothing, and the OnWrite hook runs
// after the guard and before the statements.
func TestPGStoreWriteIsOneTransactionAfterTheGuard(t *testing.T) {
	s, term, c := pgEnv(t)
	var seen []string
	s.OnWrite = func(kind string) { seen = append(seen, kind) }
	if _, err := s.Create(bg, term, Row{Name: "a", SubmissionURL: "https://a.example", VKey: strings.Repeat("k", 24) + "a", CreatedBy: "x"}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "create" {
		t.Fatalf("hook calls: %v", seen)
	}
	// a deposed term: the hook is not called, so a crash point after the guard is never reached by a deposed leader
	seen = nil
	if _, err := s.Create(bg, term+5, Row{Name: "b", SubmissionURL: "https://b.example", VKey: strings.Repeat("k", 24) + "b", CreatedBy: "x"}); !errors.Is(err, scheduler.ErrDeposed) {
		t.Fatal(err)
	}
	if len(seen) != 0 {
		t.Errorf("the hook ran for a deposed term: %v", seen)
	}
	// the cosignature and the state are one transaction: a state the table refuses takes the cosignature with it
	rows, _ := s.Witnesses(bg)
	cs := Cosignature{WitnessID: rows[0].ID, LogID: 1, Size: 1, Name: "n", Time: 1, Sig: make([]byte, 64)}
	if err := s.PutCosignature(bg, term, cs, State{WitnessID: rows[0].ID, LogID: 1, CosignedSize: -1}, rows[0].Revision); err == nil {
		t.Fatal("a negative size was stored")
	}
	var n int
	if err := c.QueryRow(bg, `SELECT count(*) FROM kingres_cp.ledger_cosignature`).Scan(&n); err != nil || n != 0 {
		t.Errorf("the cosignature of a failed transaction stayed: %d %v", n, err)
	}
}

// The migration itself: the objects exist after Migrate, a second run changes nothing, and it sits in the number of this line.
func TestWitnessMigrationObjects(t *testing.T) {
	_, _, c := pgEnv(t)
	for _, tbl := range []string{"ledger_witness", "ledger_cosignature", "ledger_witness_state"} {
		var ok bool
		if err := c.QueryRow(bg, `SELECT to_regclass($1) IS NOT NULL`, "kingres_cp."+tbl).Scan(&ok); err != nil || !ok {
			t.Errorf("table %s: %v %v", tbl, ok, err)
		}
	}
	for _, col := range []string{"witness_threshold", "witness_max_age_seconds", "witness_max_skew_seconds", "witness_assumed_colluding"} {
		var ok bool
		if err := c.QueryRow(bg, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'kingres_cp' AND table_name = 'ledger_cluster' AND column_name = $1)`, col).Scan(&ok); err != nil || !ok {
			t.Errorf("column %s: %v %v", col, ok, err)
		}
	}
	var def Settings
	if err := c.QueryRow(bg, `SELECT witness_threshold, witness_max_age_seconds, witness_max_skew_seconds, witness_assumed_colluding FROM kingres_cp.ledger_cluster`).
		Scan(&def.Threshold, &def.MaxAgeSeconds, &def.MaxSkewSeconds, &def.AssumedColluding); err != nil || def != DefaultSettings() {
		t.Errorf("the defaults of an upgraded cluster: %+v %v", def, err)
	}
	before, err := sysdb.Migrate(bg, c)
	if err != nil {
		t.Fatal(err)
	}
	again, err := sysdb.Migrate(bg, c)
	if err != nil || again != before {
		t.Errorf("a second run: %d %d %v", before, again, err)
	}
	var recorded bool
	if err := c.QueryRow(bg, `SELECT EXISTS (SELECT 1 FROM kingres_cp.schema_migration WHERE version = 980)`).Scan(&recorded); err != nil || !recorded {
		t.Errorf("migration 980 is not recorded: %v %v", recorded, err)
	}
}
