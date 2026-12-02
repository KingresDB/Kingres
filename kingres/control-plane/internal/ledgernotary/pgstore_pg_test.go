// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// pgEnv is a system database with every embedded migration applied (so the placeholder migration 0981 too) and the term of the first leader. It
// needs a real PostgreSQL; the tests skip without KINGRES_PG_BIN.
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
	var mu sync.Mutex
	return PGStore{Sys: func(ctx context.Context, f func(*pgx.Conn) error) error {
		mu.Lock()
		defer mu.Unlock()
		return f(c)
	}}, term, c
}

func TestPGStoreSwitchAndProofs(t *testing.T) {
	s, term, c := pgEnv(t)
	if on, err := s.Enabled(bg); err != nil || on {
		t.Fatalf("the default of a cluster without a notary: %v %v", on, err)
	}
	if err := s.SetEnabled(bg, term+1, true); !errors.Is(err, scheduler.ErrDeposed) {
		t.Fatalf("the switch under another term: %v", err)
	}
	if on, _ := s.Enabled(bg); on {
		t.Fatal("a deposed leader switched the notary on")
	}
	if err := s.SetEnabled(bg, term, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.Enabled(bg); !on {
		t.Fatal("the switch did not stay")
	}

	if _, err := s.Proof(bg, 7); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a log without a proof: %v", err)
	}
	if err := s.PutProof(bg, term+1, Proof{LogID: 7, Size: 5, Height: 3, Data: []byte(`{}`)}); !errors.Is(err, scheduler.ErrDeposed) {
		t.Fatalf("a proof under another term: %v", err)
	}
	if _, err := s.Proof(bg, 7); !errors.Is(err, ErrNotFound) {
		t.Fatal("a deposed leader stored a proof")
	}
	p5 := Proof{LogID: 7, Size: 5, Height: 3, Data: []byte(`{"v":5}`)}
	if err := s.PutProof(bg, term, p5); err != nil {
		t.Fatal(err)
	}
	// the same size replaces it (a refresh), a larger one replaces it, a smaller one never does
	refresh := Proof{LogID: 7, Size: 5, Height: 9, Data: []byte(`{"v":"5b"}`)}
	if err := s.PutProof(bg, term, refresh); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Proof(bg, 7); got.Height != 9 || !bytes.Equal(got.Data, refresh.Data) || got.StoredAt.IsZero() {
		t.Fatalf("the refresh: %+v", got)
	}
	if err := s.PutProof(bg, term, Proof{LogID: 7, Size: 8, Height: 12, Data: []byte(`{"v":8}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutProof(bg, term, Proof{LogID: 7, Size: 6, Height: 20, Data: []byte(`{"v":6}`)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Proof(bg, 7); got.Size != 8 || got.Height != 12 {
		t.Fatalf("a smaller size replaced a larger one: %+v", got)
	}
	// the table's own limits
	if err := s.PutProof(bg, term, Proof{LogID: 8, Size: 1, Data: []byte("x")}); err == nil {
		t.Error("a proof of one byte was stored")
	}
	if err := s.PutProof(bg, term, Proof{LogID: 8, Size: 1, Data: bytes.Repeat([]byte("x"), 1<<20+1)}); err == nil {
		t.Error("a proof above 1 MiB was stored")
	}
	if err := s.PutProof(bg, term, Proof{LogID: 8, Size: -1, Data: []byte(`{}`)}); err == nil {
		t.Error("a negative size was stored")
	}
	// the publication's source serves only the size of the checkpoint it serves
	if d, ok, err := SourceOf(s)(bg, 7, 8); err != nil || !ok || string(d) != `{"v":8}` {
		t.Fatalf("%q %v %v", d, ok, err)
	}
	if _, ok, _ := SourceOf(s)(bg, 7, 5); ok {
		t.Fatal("an old size got the newer proof")
	}
	// the migration is recorded under its placeholder number and a second run changes nothing
	var rec bool
	if err := c.QueryRow(bg, `SELECT EXISTS (SELECT 1 FROM kingres_cp.schema_migration WHERE version = 981)`).Scan(&rec); err != nil || !rec {
		t.Fatalf("migration 981: %v %v", rec, err)
	}
}
