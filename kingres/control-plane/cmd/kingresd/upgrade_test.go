// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradebackend"
)

type countDB struct{ execs, queries, rows int }

func (c *countDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.execs++
	return pgconn.CommandTag{}, nil
}
func (c *countDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	c.queries++
	return nil, errors.New("fake")
}
func (c *countDB) QueryRow(context.Context, string, ...any) pgx.Row { c.rows++; return errRow{nil} }

// The repository is given the connection of the task engine when the engine starts; until then every call says so and nothing panics.
func TestTheUpgradeDatabaseIsLateButSafe(t *testing.T) {
	l := &lateDB{}
	ctx := context.Background()
	if _, err := l.Exec(ctx, "x"); !errors.Is(err, errUpgradeDBNotReady) {
		t.Errorf("exec: %v", err)
	}
	if _, err := l.Query(ctx, "x"); !errors.Is(err, errUpgradeDBNotReady) {
		t.Errorf("query: %v", err)
	}
	var n int
	if err := l.QueryRow(ctx, "x").Scan(&n); !errors.Is(err, errUpgradeDBNotReady) {
		t.Errorf("queryrow: %v", err)
	}
	db := &countDB{}
	l.set(db)
	_, _ = l.Exec(ctx, "x")
	_, _ = l.Query(ctx, "x")
	_ = l.QueryRow(ctx, "x").Scan(&n)
	if db.execs != 1 || db.queries != 1 || db.rows != 1 {
		t.Errorf("the calls did not reach the connection: %+v", db)
	}
}

// The audit event of the start is written once for a task, however often the step runs again.
func TestTheStartOfARunIsAuditedOnce(t *testing.T) {
	var events []audit.Event
	op := &upgradeOperator{audit: func(_ context.Context, ev audit.Event) { events = append(events, ev) }}
	in := clusterupgrade.Input{Version: "0.3.0", Servers: []clusterupgrade.Server{{ID: "10.0.0.1", Platform: "deb-amd64", Files: []string{"a"}}}}
	for i := 0; i < 3; i++ {
		if err := op.RecordStart(context.Background(), 42, in); err != nil {
			t.Fatal(err)
		}
	}
	if err := op.RecordStart(context.Background(), 43, in); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Action != "upgrade.start" || events[0].TaskID == nil || *events[0].TaskID != 42 || events[0].Details["version"] != "0.3.0" || events[1].TaskID == nil || *events[1].TaskID != 43 {
		t.Errorf("%+v", events)
	}
}

// What this build does not do yet answers with the name of the part, so that a step that needs it ends with a reason and a start is refused before.
func TestThePartsThatAreNotConnectedSayWhichTheyAre(t *testing.T) {
	op := &upgradeOperator{}
	ctx := context.Background()
	errs := []error{
		func() error { _, err := op.ReadSettings(ctx, nil); return err }(),
		op.WriteSettings(ctx, nil), op.SwitchVisibilityOff(ctx),
		func() error { _, err := op.RestoreVisibility(ctx); return err }(),
		func() error { _, err := op.PrimariesDisplaced(ctx); return err }(),
		op.RestorePrimaries(ctx),
		upgradeObserver{}.FinalCheck(ctx, clusterupgrade.Input{}),
	}
	for i, err := range errs {
		if !errors.Is(err, upgradebackend.ErrNotWired) {
			t.Errorf("part %d: %v", i, err)
		}
	}
	if len(upgradeUnread) == 0 || !strings.Contains(strings.Join(upgradeUnread, ";"), "check_cluster()") {
		t.Errorf("the unread facts: %v", upgradeUnread)
	}
	if upgradeReceiveOf(nil) != nil {
		t.Error("a server without the upgrade answers the receive call")
	}
	if err := op.RestorePoint(ctx); err == nil {
		t.Error("a restore point outside a run")
	}
}
