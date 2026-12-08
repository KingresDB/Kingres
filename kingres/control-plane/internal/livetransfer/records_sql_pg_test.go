// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The SQL of the records that the unit tests meet only through fakes: the conditional forward move of the journal, the conditional move of the observer, the
// compare-and-set of the rotation link, the references of a role secret and the list of pending secrets, each against the real migration.

func TestJournalTransitionOnARealRecord(t *testing.T) {
	ctx := context.Background()
	conn := sysConn(t)
	var ready, abandoning int64
	if err := conn.QueryRow(ctx, insertTransfer, "out", "a", "ready").Scan(&ready); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, insertTransfer, "out", "b", "abandoning").Scan(&abandoning); err != nil {
		t.Fatal(err)
	}
	state := func(id int64) (s string, d *string) {
		if err := conn.QueryRow(ctx, `SELECT state, state_detail FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&s, &d); err != nil {
			t.Fatal(err)
		}
		return s, d
	}
	jr := func(id int64) livetransfer.RecordsJournal {
		return livetransfer.RecordsJournal{TransferID: id, Records: recordsOn(conn)}
	}
	// a forward move of a ready transfer goes through and clears the detail
	if err := jr(ready).Transition(ctx, livetransfer.StateCopying, "ok"); err != nil {
		t.Fatal(err)
	}
	if s, d := state(ready); s != "copying" || d == nil || *d != "ok" {
		t.Errorf("%s %v", s, d)
	}
	if err := jr(ready).Transition(ctx, livetransfer.StateStreaming, ""); err != nil {
		t.Fatal(err)
	}
	if s, d := state(ready); s != "streaming" || d != nil {
		t.Errorf("%s %v", s, d)
	}
	// a forward move never replaces an abandon, and says so
	if err := jr(abandoning).Transition(ctx, livetransfer.StateCopying, ""); !errors.Is(err, livetransfer.ErrTransitionRefused) {
		t.Errorf("a forward move over an abandon: %v", err)
	}
	if s, _ := state(abandoning); s != "abandoning" {
		t.Errorf("the abandon was replaced by %s", s)
	}
	// the end of an abandon always goes through, and an end is never moved forward again
	if err := jr(abandoning).Transition(ctx, livetransfer.StateAbandoned, ""); err != nil {
		t.Fatal(err)
	}
	if err := jr(abandoning).Transition(ctx, livetransfer.StateStreaming, ""); !errors.Is(err, livetransfer.ErrTransitionRefused) {
		t.Errorf("a forward move over an end: %v", err)
	}
	if s, _ := state(abandoning); s != "abandoned" {
		t.Errorf("%s", s)
	}
}

func TestRecordsStateMoveIsConditional(t *testing.T) {
	ctx := context.Background()
	conn := sysConn(t)
	var id int64
	if err := conn.QueryRow(ctx, insertTransfer, "out", "a", "copying").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state_detail = 'x' WHERE transfer_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	mv := livetransfer.RecordsStateMove{Records: recordsOn(conn)}
	if moved, err := mv.Move(ctx, id, livetransfer.StateStreaming, livetransfer.StateCopying); err != nil || moved {
		t.Fatalf("a move from the wrong state: %v %v", moved, err)
	}
	if moved, err := mv.Move(ctx, id, livetransfer.StateCopying, livetransfer.StateStreaming); err != nil || !moved {
		t.Fatalf("%v %v", moved, err)
	}
	var s string
	var d *string
	if err := conn.QueryRow(ctx, `SELECT state, state_detail FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&s, &d); err != nil || s != "streaming" || d != nil {
		t.Errorf("%s %v %v", s, d, err)
	}
	// the same move again: the transfer is no longer copying
	if moved, _ := mv.Move(ctx, id, livetransfer.StateCopying, livetransfer.StateStreaming); moved {
		t.Error("a second move of the same step")
	}
}

func TestRotationLinkCompareAndSetOnARealRecord(t *testing.T) {
	ctx := context.Background()
	conn := sysConn(t)
	var id int64
	if err := conn.QueryRow(ctx, insertTransfer, "out", "a", "streaming").Scan(&id); err != nil {
		t.Fatal(err)
	}
	l := livetransfer.RecordsRotationLink{Records: recordsOn(conn)}
	if sid, gen, err := l.Next(ctx, id); err != nil || sid != "" || gen != 0 {
		t.Fatalf("a transfer with no rotation: %q %d %v", sid, gen, err)
	}
	if g, err := l.Generation(ctx, id); err != nil || g != 1 {
		t.Fatalf("generation of an unrotated transfer: %d %v", g, err)
	}
	if won, err := l.ReserveNext(ctx, id, "sec-2", 2); err != nil || !won {
		t.Fatalf("%v %v", won, err)
	}
	if won, err := l.ReserveNext(ctx, id, "sec-other", 2); err != nil || won {
		t.Fatalf("a second reservation won: %v %v", won, err)
	}
	if sid, gen, err := l.Next(ctx, id); err != nil || sid != "sec-2" || gen != 2 {
		t.Fatalf("%q %d %v", sid, gen, err)
	}
	// a clear of another id leaves the reservation
	if err := l.ClearNext(ctx, id, "sec-other"); err != nil {
		t.Fatal(err)
	}
	if sid, _, _ := l.Next(ctx, id); sid != "sec-2" {
		t.Errorf("a clear of another id removed the reservation: %q", sid)
	}
	// promote: a wrong id and a wrong generation move nothing
	if ok, err := l.Promote(ctx, id, "sec-other", 2); err != nil || ok {
		t.Errorf("wrong id: %v %v", ok, err)
	}
	if ok, err := l.Promote(ctx, id, "sec-2", 3); err != nil || ok {
		t.Errorf("wrong generation: %v %v", ok, err)
	}
	if ok, err := l.Promote(ctx, id, "sec-2", 2); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	var role *string
	var progress string
	if err := conn.QueryRow(ctx, `SELECT role_secret_id, progress::text FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&role, &progress); err != nil || role == nil || *role != "sec-2" {
		t.Fatalf("%v %v", role, err)
	}
	if g, err := l.Generation(ctx, id); err != nil || g != 2 {
		t.Errorf("generation after the promote: %d %v (%s)", g, err, progress)
	}
	if sid, gen, _ := l.Next(ctx, id); sid != "" || gen != 0 {
		t.Errorf("the reservation is still there: %q %d", sid, gen)
	}
	if ok, _ := l.Promote(ctx, id, "sec-2", 2); ok {
		t.Error("a second promote went through")
	}
	// the generation is a compare-and-set: a reservation for 4 cannot be promoted while the role is at 2
	if won, _ := l.ReserveNext(ctx, id, "sec-4", 4); !won {
		t.Fatal("reserve 4")
	}
	if ok, _ := l.Promote(ctx, id, "sec-4", 4); ok {
		t.Error("a promote that skips a generation went through")
	}
	if err := l.ClearNext(ctx, id, "sec-4"); err != nil {
		t.Fatal(err)
	}
	if sid, _, _ := l.Next(ctx, id); sid != "" {
		t.Errorf("clear: %q", sid)
	}
}

func TestReferencingAndOlderOnARealRecord(t *testing.T) {
	ctx := context.Background()
	conn := sysConn(t)
	var a, b int64
	if err := conn.QueryRow(ctx, insertTransfer, "out", "a", "streaming").Scan(&a); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, insertTransfer, "out", "b", "streaming").Scan(&b); err != nil {
		t.Fatal(err)
	}
	link := livetransfer.RecordsRoleLink{Records: recordsOn(conn)}
	if won, err := link.Reserve(ctx, a, "s-role"); err != nil || !won {
		t.Fatalf("%v %v", won, err)
	}
	if won, _ := link.Reserve(ctx, a, "s-other"); won {
		t.Error("a second reserve won")
	}
	rot := livetransfer.RecordsRotationLink{Records: recordsOn(conn)}
	if won, err := rot.ReserveNext(ctx, b, "s-next", 2); err != nil || !won {
		t.Fatalf("%v %v", won, err)
	}
	for _, c := range []struct {
		sid  string
		want []int64
	}{{"s-role", []int64{a}}, {"s-next", []int64{b}}, {"s-none", nil}} {
		got, err := link.Referencing(ctx, c.sid)
		if err != nil || len(got) != len(c.want) || (len(got) == 1 && got[0] != c.want[0]) {
			t.Errorf("%s: %v %v", c.sid, got, err)
		}
	}
	p := livetransfer.SecretPending{Records: recordsOn(conn)}
	for _, id := range []string{"s-role", "s-next", "s-lost", "s-young"} {
		if err := p.Mark(ctx, id, secretstore.KindTransferRole); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Mark(ctx, "s-lost", secretstore.KindTransferRole); err != nil {
		t.Fatalf("a second mark is not an error: %v", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer_secret_pending SET created_at = now() - interval '1 hour' WHERE secret_id <> 's-young'`); err != nil {
		t.Fatal(err)
	}
	due, err := p.Older(ctx, 10*time.Minute)
	if err != nil || len(due) != 1 || due[0].ID != "s-lost" || due[0].Kind != secretstore.KindTransferRole {
		t.Fatalf("%v %v", due, err)
	}
	// the two that a row names left the list; the young one stays on it
	var left int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.live_transfer_secret_pending`).Scan(&left); err != nil || left != 2 {
		t.Errorf("%d entries left (%v), want s-lost and s-young", left, err)
	}
	removed, failed, err := livetransfer.SweepSecrets(ctx, p, 10*time.Minute, func(context.Context, livetransfer.PendingSecret) error { return nil })
	if err != nil || removed != 1 || len(failed) != 0 {
		t.Errorf("%d %v %v", removed, failed, err)
	}
}
