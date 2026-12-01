// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package abandon_test

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// Design 9.5: when the control plane is back it reads the journal, marks the lineage chain_broken, raises the alert and audits the act.
func TestTheLeaderMarksTheLineageBrokenFromTheJournal(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	ctx := context.Background()
	in := pgtest.Start(t, nil)
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	rp, err := catalog.CreateRepository(ctx, sys, "r1", "directory", []byte(`{"path":"/r"}`), []byte(`{}`), "id-1", "tester")
	if err != nil {
		t.Fatal(err)
	}
	lin := repo.Lineage{GroupID: 2, SystemIdentifier: "77"}
	l, err := catalog.EnsureLineage(ctx, sys, rp.ID, lin, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.SetLineageState(ctx, sys, l.ID, "archiving"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// a summaries exit does not break the archive chain; an abandon does
	_ = abandon.Append(dir, abandon.Entry{Instance: 3, Kind: abandon.KindSummaries, Actor: "root", Reason: "lag", Lineage: lin})
	al := &alerts{}
	var audited []abandon.Entry
	h := &abandon.Handler{DB: sys, RepositoryID: rp.ID, Alerts: al, Host: "s1", Audit: func(_ context.Context, e abandon.Entry) error { audited = append(audited, e); return nil }}
	if _, err := h.Reconcile(ctx, dir); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		var s string
		if err := sys.QueryRow(ctx, `SELECT state FROM kingres_cp.backup_lineage WHERE id = $1`, l.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if state() != "archiving" {
		t.Fatalf("a summaries exit broke the archive chain: %s", state())
	}
	_ = abandon.Append(dir, abandon.Entry{Instance: 3, Kind: abandon.KindArchive, Actor: "root", Reason: "disk", Lineage: lin})
	if _, err := h.Reconcile(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if state() != "chain_broken" {
		t.Fatalf("the lineage is %s", state())
	}
	if len(audited) != 2 || audited[1].Actor != "root" || audited[1].Reason != "disk" {
		t.Fatalf("%+v", audited)
	}
	if got := al.raised[len(al.raised)-1]; got != "archiveAbandoned|critical|server:s1|aspect:instance:3" {
		t.Fatalf("%v", al.raised)
	}
}
