// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

func newRecords(t *testing.T) (cdcstore.Records, *pgx.Conn) {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	if _, err := c.Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	db := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	return cdcstore.Records{Run: func(ctx context.Context, f func(pgx.Tx) error) error {
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}}, db
}

func code(err error) string {
	var e *cdcstore.Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err != nil {
		return "other: " + err.Error()
	}
	return ""
}

var who = cdcstore.Actor{Name: "root", OID: 1}

func src() cdcstore.SourceInput {
	return cdcstore.SourceInput{Name: "src1", Kind: "mysql", Host: "db.example", Port: 3306, Database: "app", User: "mirror", SSLMode: "verify-full", SecretID: "slot-1"}
}

func TestSources(t *testing.T) {
	r, _ := newRecords(t)
	ctx := context.Background()
	s, err := r.CreateSource(ctx, src(), who)
	if err != nil || !s.HasSecret || s.SecretGeneration != 0 {
		t.Fatalf("create: %+v %v", s, err)
	}
	if _, err := r.CreateSource(ctx, src(), who); code(err) != cdcstore.CodeDuplicate {
		t.Errorf("a second source of the same name: %v", err)
	}
	bad := src()
	bad.Name, bad.Kind = "x", "sybase"
	if _, err := r.CreateSource(ctx, bad, who); code(err) != cdcstore.CodeBadInput {
		t.Errorf("a bad kind: %v", err)
	}
	// a change of the address without a new secret is refused (C12); with one the generation rises; a change of the TLS pin alone is fine
	up := src()
	up.Host, up.SecretID = "other.example", ""
	if _, err := r.UpdateSource(ctx, s.ID, up); code(err) != "secret_rebind_required" {
		t.Errorf("a moved source without a secret: %v", err)
	}
	up.SecretID = "slot-2"
	if got, err := r.UpdateSource(ctx, s.ID, up); err != nil || got.SecretGeneration != 1 || got.SecretID != "slot-2" || got.Host != "other.example" {
		t.Errorf("a moved source with a secret: %+v %v", got, err)
	}
	pin := up
	pin.SecretID, pin.CADigest = "", "sha256:ab"
	if got, err := r.UpdateSource(ctx, s.ID, pin); err != nil || got.SecretGeneration != 1 || got.SecretID != "slot-2" || got.CADigest != "sha256:ab" {
		t.Errorf("a pin change: %+v %v", got, err)
	}
	if _, err := r.GetSource(ctx, 999); code(err) != cdcstore.CodeNotFound {
		t.Errorf("an unknown source: %v", err)
	}
	if err := r.RecordSourceTest(ctx, s.ID, "ok", "8.0.36"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.GetSource(ctx, s.ID); got.LastTestCode != "ok" || got.LastTestVersion != "8.0.36" || got.LastTestAt == nil {
		t.Errorf("test record: %+v", got)
	}
	m, err := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m1", SourceID: s.ID, Database: "target"}, who)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.DeleteSource(ctx, s.ID); code(err) != cdcstore.CodeSourceInUse {
		t.Errorf("a source in use: %v", err)
	}
	if err := r.DeleteMirror(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if slot, err := r.DeleteSource(ctx, s.ID); err != nil || slot != "slot-2" {
		t.Errorf("delete: %q %v", slot, err)
	}
}

func TestMirrorLifecycleAndSettings(t *testing.T) {
	r, db := newRecords(t)
	ctx := context.Background()
	s, _ := r.CreateSource(ctx, src(), who)
	m, err := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m1", SourceID: s.ID, Database: "target"}, who)
	if err != nil {
		t.Fatal(err)
	}
	// the owner's defaults: block (P25-6), pause (P25-11)
	if m.State != "draft" || m.OnTruncate != "block" || m.OnBlockedTable != "pause" || m.NameCase != "lower" || m.SnapshotMode != "auto" {
		t.Fatalf("defaults: %+v", m)
	}
	if _, err := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m2", SourceID: 99, Database: "t"}, who); code(err) != cdcstore.CodeNotFound {
		t.Errorf("an unknown source: %v", err)
	}
	if _, err := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m3", SourceID: s.ID, Database: "t", OnTruncate: "ignore"}, who); code(err) != cdcstore.CodeBadInput {
		t.Errorf("a bad onTruncate: %v", err)
	}
	if err := r.AddTables(ctx, m.ID, []cdcstore.TableInput{
		{SourceSchema: "app", SourceTable: "orders", TargetSchema: "app", TargetTable: "orders", Kind: "distributed", StructureDigest: "d1"},
		{SourceSchema: "app", SourceTable: "refs", TargetSchema: "app", TargetTable: "refs", Kind: "reference", StructureDigest: "d2"},
	}); err != nil {
		t.Fatal(err)
	}
	// settings are not applicable to a draft (section 16): 409 settings_not_applicable
	if _, _, err := r.UpdateSettings(ctx, m.ID, "apply", nil); code(err) != cdcmirror.CodeSettingsNotApplic {
		t.Errorf("settings on a draft: %v", err)
	}
	// a draft cannot be paused; the cutover rules and the edges answer with invalid_state
	if _, err := r.Transition(ctx, m.ID, cdcmirror.ReqPause, ""); code(err) != cdcmirror.CodeInvalidState {
		t.Errorf("pause of a draft: %v", err)
	}
	for _, q := range []string{`UPDATE kingres_cp.cdc_mirror SET state = 'streaming'`} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// a streaming mirror: tables cannot be replaced, settings both ways, journaled with the old and the new value
	if err := r.AddTables(ctx, m.ID, nil); code(err) != cdcmirror.CodeMirrorActive {
		t.Errorf("tables of a running mirror: %v", err)
	}
	got, ch, err := r.UpdateSettings(ctx, m.ID, "apply", []cdcstore.TableSettings{{Schema: "app", Table: "orders", OnTruncate: "block"}, {Schema: "app", Table: "refs", OnTruncate: "inherit"}})
	if err != nil || got.OnTruncate != "apply" {
		t.Fatalf("settings: %+v %v", got, err)
	}
	if len(ch) != 2 || ch[0] != (cdcstore.SettingsChange{Scope: "mirror", Old: "block", New: "apply"}) || ch[1] != (cdcstore.SettingsChange{Scope: "app.orders", Old: "inherit", New: "block"}) {
		t.Errorf("changes: %+v", ch)
	}
	if _, ch, err := r.UpdateSettings(ctx, m.ID, "apply", nil); err != nil || len(ch) != 0 {
		t.Errorf("no change: %+v %v", ch, err)
	}
	if _, _, err := r.UpdateSettings(ctx, m.ID, "", []cdcstore.TableSettings{{Schema: "app", Table: "nope", OnTruncate: "block"}}); code(err) != cdcstore.CodeNotFound {
		t.Errorf("an unknown table: %v", err)
	}
	ts, _ := r.ListTables(ctx, m.ID)
	if len(ts) != 2 || ts[0].OnTruncate != "block" || ts[1].OnTruncate != "inherit" {
		t.Errorf("tables: %+v", ts)
	}
	ev, _ := r.ListEvents(ctx, m.ID, 0, 10)
	if len(ev) != 2 || ev[0].Code != "settings_changed" || ev[0].Table != "app.orders" {
		t.Errorf("journal: %+v", ev)
	}
	var d map[string]string
	_ = json.Unmarshal(ev[0].Info, &d)
	if d["old"] != "inherit" || d["new"] != "block" {
		t.Errorf("journal detail: %v", d)
	}
	if m, err := r.Transition(ctx, m.ID, cdcmirror.ReqPause, "operator"); err != nil || m.State != "paused" || m.StateDetail != "operator" {
		t.Errorf("pause: %+v %v", m, err)
	}
	if m, err := r.Transition(ctx, m.ID, cdcmirror.ReqResume, ""); err != nil || m.State != "streaming" || m.StateDetail != "" {
		t.Errorf("resume: %+v %v", m, err)
	}
	if err := r.DeleteMirror(ctx, m.ID); code(err) != cdcmirror.CodeMirrorActive {
		t.Errorf("delete of a streaming mirror: %v", err)
	}
}

func TestTableActions(t *testing.T) {
	r, db := newRecords(t)
	ctx := context.Background()
	s, _ := r.CreateSource(ctx, src(), who)
	m, _ := r.CreateMirror(ctx, cdcstore.MirrorInput{Name: "m1", SourceID: s.ID, Database: "target"}, who)
	_ = r.AddTables(ctx, m.ID, []cdcstore.TableInput{
		{SourceSchema: "app", SourceTable: "a", TargetSchema: "app", TargetTable: "a", Kind: "local", StructureDigest: "d"},
		{SourceSchema: "app", SourceTable: "b", TargetSchema: "app", TargetTable: "b", Kind: "local", StructureDigest: "d"},
		{SourceSchema: "app", SourceTable: "c", TargetSchema: "app", TargetTable: "c", Kind: "local", StructureDigest: "d"},
	})
	for _, q := range []string{
		`UPDATE kingres_cp.cdc_mirror SET state = 'paused'`,
		`UPDATE kingres_cp.cdc_mirror_table SET state = 'blocked', blocked_code = 'truncate_seen', blocked_at = '{"lsn":"0/1"}' WHERE source_table = 'a'`,
		`UPDATE kingres_cp.cdc_mirror_table SET state = 'blocked', blocked_code = 'truncate_seen', skipped_events = 3 WHERE source_table = 'b'`,
		`UPDATE kingres_cp.cdc_mirror_table SET state = 'mirrored' WHERE source_table = 'c'`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// a table that skipped events is never resumed without a re-snapshot (E4 and C4)
	if err := r.ApproveTruncate(ctx, m.ID, "app", "b"); code(err) != cdcmirror.CodeResnapshotRequired {
		t.Errorf("apply on a table that skipped: %v", err)
	}
	if err := r.RetryTable(ctx, m.ID, "app", "b"); code(err) != cdcmirror.CodeResnapshotRequired {
		t.Errorf("retry of a table that skipped: %v", err)
	}
	if err := r.ApproveTruncate(ctx, m.ID, "app", "c"); code(err) != cdcmirror.CodeNothingToApply {
		t.Errorf("apply on a table that is not blocked: %v", err)
	}
	if err := r.ApproveTruncate(ctx, m.ID, "app", "a"); err != nil {
		t.Fatal(err)
	}
	var approved string
	if err := db.QueryRow(ctx, `SELECT truncate_approved::text FROM kingres_cp.cdc_mirror_table WHERE source_table = 'a'`).Scan(&approved); err != nil || approved != `{"lsn": "0/1"}` {
		t.Errorf("approval: %q %v", approved, err)
	}
	if err := r.RetryTable(ctx, m.ID, "app", "a"); err != nil {
		t.Fatal(err)
	}
	if err := r.ExcludeTable(ctx, m.ID, "app", "b"); err != nil {
		t.Fatal(err)
	}
	if err := r.ExcludeTable(ctx, m.ID, "app", "b"); code(err) != cdcmirror.CodeInvalidState {
		t.Errorf("exclude twice: %v", err)
	}
	ts, _ := r.ListTables(ctx, m.ID)
	if ts[0].State != "pending" || ts[1].State != "excluded" || ts[2].State != "mirrored" {
		t.Errorf("states: %+v", ts)
	}
	if _, err := r.ListTables(ctx, 999); code(err) != cdcstore.CodeNotFound {
		t.Errorf("unknown mirror: %v", err)
	}
	// paging of the journal: newest first, before the last id seen
	ev, _ := r.ListEvents(ctx, m.ID, 0, 2)
	more, _ := r.ListEvents(ctx, m.ID, ev[len(ev)-1].ID, 10)
	if len(ev) != 2 || len(more) == 0 || more[0].ID >= ev[1].ID {
		t.Errorf("paging: %d then %d", len(ev), len(more))
	}
}
