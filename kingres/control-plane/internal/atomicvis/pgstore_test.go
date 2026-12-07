// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/atomicvis"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The store in kingres_cp on a real PostgreSQL (the migration 0058 runs too). The test skips without KINGRES_PG_BIN.
func TestPGStore(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	if _, err := sysdb.Migrate(ctx, in.Connect(t, "kingres_system")); err != nil {
		t.Fatal(err)
	}
	st := atomicvis.PGStore{Sys: func(ctx context.Context, f func(c *pgx.Conn) error) error {
		cfg, err := pgx.ParseConfig(in.DSN("kingres_system"))
		if err != nil {
			return err
		}
		c, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		return f(c)
	}}

	// A database without a row is off, not ready.
	got, err := st.Get(ctx, "shop")
	if err != nil || got.Mode != atomicvis.ModeOff || got.Scope != atomicvis.ScopeAutocommit || got.ClusterReady || got.Database != "shop" {
		t.Fatalf("%+v %v", got, err)
	}
	want := atomicvis.DBState{Database: "shop", Mode: atomicvis.ModeObserve, Scope: atomicvis.ScopeAutocommit, ClusterReady: false, GapReason: "group 1 was promoted", CatalogVersion: 7,
		ExpectedHash: "abc", GapGen: 3, Primaries: map[int32]int32{0: 1, 2: 5}, UpdatedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), UpdatedBy: "alice"}
	if err := st.Put(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, err = st.Get(ctx, "shop"); err != nil || got.Mode != want.Mode || got.GapReason != want.GapReason || got.CatalogVersion != 7 || got.ExpectedHash != "abc" || got.GapGen != 3 || len(got.Primaries) != 2 || got.Primaries[2] != 5 || got.UpdatedBy != "alice" || !got.UpdatedAt.Equal(want.UpdatedAt) {
		t.Fatalf("%+v %v", got, err)
	}
	want.Mode, want.Scope, want.ClusterReady, want.GapReason = atomicvis.ModeEnforce, atomicvis.ScopeStatements, true, ""
	if err := st.Put(ctx, want); err != nil {
		t.Fatal(err)
	}
	_ = st.Put(ctx, atomicvis.DBState{Database: "a", Mode: atomicvis.ModeRecord, Scope: atomicvis.ScopeAutocommit})
	list, err := st.List(ctx)
	if err != nil || len(list) != 2 || list[0].Database != "a" || list[1].Mode != atomicvis.ModeEnforce || list[1].Scope != atomicvis.ScopeStatements || !list[1].ClusterReady {
		t.Fatalf("%+v %v", list, err)
	}
	if err := st.Delete(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.Get(ctx, "shop"); got.Mode != atomicvis.ModeOff {
		t.Fatalf("not deleted: %+v", got)
	}
	// The row must not accept a mode that is none.
	if err := st.Put(ctx, atomicvis.DBState{Database: "x", Mode: "strict", Scope: atomicvis.ScopeAutocommit}); err == nil {
		t.Fatal("the table accepted a mode that is none")
	}

	// The kill switch: absent is off; the row is replaced, never doubled.
	k, err := st.Kill(ctx)
	if err != nil || k.Active || !k.Since.IsZero() {
		t.Fatalf("%+v %v", k, err)
	}
	since := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	if err := st.PutKill(ctx, atomicvis.KillState{Active: true, Since: since, By: "bob"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutKill(ctx, atomicvis.KillState{Active: false, Since: since.Add(time.Hour), By: "alice"}); err != nil {
		t.Fatal(err)
	}
	if k, err = st.Kill(ctx); err != nil || k.Active || k.By != "alice" || !k.Since.Equal(since.Add(time.Hour)) {
		t.Fatalf("%+v %v", k, err)
	}
}
