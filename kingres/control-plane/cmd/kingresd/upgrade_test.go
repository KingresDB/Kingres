// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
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
	op := &upgradeStart{audit: func(_ context.Context, ev audit.Event) { events = append(events, ev) }}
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

func TestTheGlueOutsideARunOrWithoutItsParts(t *testing.T) {
	ctx := context.Background()
	if upgradeReceiveOf(nil) != nil {
		t.Error("a server without the upgrade answers the receive call")
	}
	if restoreOf(nil) != nil {
		t.Error("a server without the failover service restores primaries")
	}
	if err := restorePoint(&ops.Ops{})(ctx); err == nil {
		t.Error("a restore point outside a run")
	}
	if cfgLeaderOf(nil) != nil {
		t.Error("a configuration leader without the configuration parts")
	}
	// no phase 8 in this tree: no mode, nothing to lower or restore
	var v noVisibility
	if m, err := v.Modes(ctx); err != nil || len(m) != 0 {
		t.Errorf("%v %v", m, err)
	}
	if left, err := v.Restore(ctx); err != nil || len(left) != 0 || v.SetOff(ctx) != nil {
		t.Errorf("%v %v", left, err)
	}
}

// The preflight compares the keys of kingresd.json with the changes of the release: the keys are the top-level ones of the file, none when there is no usable file.
func TestTheKeysOfTheConfigurationFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "kingresd.json")
	if err := os.WriteFile(good, []byte(`{"listen": ":8080", "data-dir": "/var/lib/kingres", "internal-listen": ":9443"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(configKeysOf(good)(), ","); got != "data-dir,internal-listen,listen" {
		t.Errorf("%q", got)
	}
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte(`[1, 2]`), 0o600)
	for _, p := range []string{"", filepath.Join(dir, "missing.json"), bad} {
		if got := configKeysOf(p)(); len(got) != 0 {
			t.Errorf("%q: %v", p, got)
		}
	}
}
