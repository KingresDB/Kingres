// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// The repository on the tables of migration 0048, against PostgreSQL: the state, the settings, the releases, the keys and the request to pause.
func TestThePGRepositoryOnMigration0048(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	r := upgradesvc.PGRepo{DB: conn}

	if st, target, err := r.State(ctx); err != nil || st != "none" || target != "" {
		t.Fatalf("%s %q %v", st, target, err)
	}
	if err := r.SetMixed(ctx, "0.3.0"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetMixed(ctx, "0.3.0"); err != nil {
		t.Errorf("the same target again: %v", err)
	}
	if err := r.SetMixed(ctx, "0.4.0"); !errors.Is(err, upgradesvc.ErrStateMixed) {
		t.Errorf("another target: %v", err)
	}
	if st, target, _ := r.State(ctx); st != "mixed" || target != "0.3.0" {
		t.Errorf("%s %s", st, target)
	}
	if err := r.ClearState(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := r.State(ctx); st != "none" {
		t.Errorf("%s", st)
	}

	s, checked, etag, err := r.Settings(ctx)
	if err != nil || s != upgradesvc.DefaultSettings() || checked != nil || etag != "" {
		t.Fatalf("%+v %v %q %v", s, checked, etag, err)
	}
	if err := r.PutSettings(ctx, upgradesvc.Settings{CheckEnabled: true, CheckIntervalSeconds: 7200, FetchEnabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.PutSettings(ctx, upgradesvc.Settings{CheckIntervalSeconds: 100}); err == nil {
		t.Error("an interval below an hour was accepted by the table")
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := r.MarkChecked(ctx, at, `"e1"`); err != nil {
		t.Fatal(err)
	}
	if s, checked, etag, _ := r.Settings(ctx); !s.CheckEnabled || checked == nil || !checked.Equal(at) || etag != `"e1"` {
		t.Errorf("%+v %v %q", s, checked, etag)
	}

	pub := at
	for _, rec := range []upgradesvc.ReleaseRec{{Version: "0.3.0", Source: "github", PublishedAt: &pub, Notes: "n"}, {Version: "0.10.0", Source: "upload", Stored: true, Verified: true, SignedBy: "ab"}} {
		if err := r.PutRelease(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.PutRelease(ctx, upgradesvc.ReleaseRec{Version: "0.3.0", Source: "github", Notes: "changed", Stored: true}); err != nil {
		t.Fatal(err)
	}
	recs, err := r.Releases(ctx)
	if err != nil || len(recs) != 2 || recs[0].Version != "0.10.0" || recs[1].Version != "0.3.0" || !recs[1].Stored || recs[1].Notes != "changed" || recs[0].SignedBy != "ab" {
		t.Fatalf("%+v %v", recs, err)
	}
	if err := r.PutRelease(ctx, upgradesvc.ReleaseRec{Version: "latest", Source: "github"}); err == nil {
		t.Error("a version that is not three numbers")
	}

	k := upgradesvc.KeyRec{Fingerprint: "ab" + strings.Repeat("cd", 31), KeyString: "k", State: "pending", AddedBy: "u"}
	if err := r.PutKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	if err := r.PutKey(ctx, k); !errors.Is(err, upgradesvc.ErrKeyExists) {
		t.Errorf("%v", err)
	}
	if err := r.SetKeyState(ctx, k.Fingerprint, "retired"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetKeyState(ctx, "00"+k.Fingerprint[2:], "retired"); !errors.Is(err, upgradesvc.ErrNoKey) {
		t.Errorf("%v", err)
	}
	if keys, _ := r.Keys(ctx); len(keys) != 1 || keys[0].State != "retired" {
		t.Errorf("%+v", keys)
	}
	if err := r.PutKey(ctx, upgradesvc.KeyRec{Fingerprint: "short", KeyString: "k", State: "pending", AddedBy: "u"}); err == nil {
		t.Error("a fingerprint that is not 64 hex digits")
	}

	if p, _ := r.PausePending(ctx); p {
		t.Error("a request to pause at the start")
	}
	_ = r.RequestPause(ctx)
	if p, _ := r.PausePending(ctx); !p {
		t.Error("the request was not recorded")
	}
	_ = r.ClearPause(ctx)
	if p, _ := r.PausePending(ctx); p {
		t.Error("the request was not cleared")
	}
	CheckRoutingRecord(t, r)
	CheckStartAudited(t, r)
}
