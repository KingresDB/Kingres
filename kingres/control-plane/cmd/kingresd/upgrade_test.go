// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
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
	op := &upgradeStart{audit: func(_ context.Context, ev audit.Event) { events = append(events, ev) }, repo: upgradesvc.NewMemRepo()}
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

// The record that the start was audited is in the state, not in the process: a second writer with the same state (another process, a leader that took over) writes nothing, and
// a run after it writes its own.
func TestTheStartIsAuditedOncePerRunWhoeverWritesIt(t *testing.T) {
	repo := upgradesvc.NewMemRepo()
	var events []audit.Event
	write := func(ctx context.Context, ev audit.Event) { events = append(events, ev) }
	in := clusterupgrade.Input{Version: "0.3.0"}
	first := &upgradeStart{audit: write, repo: repo}
	other := &upgradeStart{audit: write, repo: repo} // a new process, the same state
	for _, s := range []*upgradeStart{first, other, first, other} {
		if err := s.RecordStart(context.Background(), 7, in); err != nil {
			t.Fatal(err)
		}
	}
	if len(events) != 1 {
		t.Fatalf("%d events for one run", len(events))
	}
	if err := other.RecordStart(context.Background(), 8, in); err != nil || len(events) != 2 {
		t.Errorf("the next run: %d events, %v", len(events), err)
	}
}

// The job runs the tick only on the manager leader, and a failure of the tick does not stop the loop.
func TestTheJobRunsOnlyOnTheLeader(t *testing.T) {
	ticks := 0
	var boom error
	p := &upgradeParts{self: "a", log: slog.New(slog.DiscardHandler), tick: func(context.Context) ([]string, error) { ticks++; return []string{"checked"}, boom }}
	leader := "b"
	p.who = func(context.Context) (string, error) { return leader, nil }
	ctx := context.Background()
	if p.pass(ctx) || ticks != 0 {
		t.Error("the tick ran on a server that is not the leader")
	}
	leader = "a"
	if !p.pass(ctx) || ticks != 1 {
		t.Error("the tick did not run on the leader")
	}
	boom = errors.New("GitHub is down")
	if !p.pass(ctx) || ticks != 2 {
		t.Error("a failing tick stopped the job")
	}
	p.who = func(context.Context) (string, error) { return "", errors.New("no leader known") }
	if p.pass(ctx) || ticks != 2 {
		t.Error("the tick ran without a leader")
	}
}

// The free space of a store that does not exist yet is the free space of its volume, not zero (a server that has received nothing blocked P8 of the first cluster run).
func TestTheSpaceOfAStoreThatDoesNotExistYet(t *testing.T) {
	dir := t.TempDir()
	if got := nearestDir(filepath.Join(dir, "a", "b", "c")); got != dir {
		t.Errorf("nearest %q, want %q", got, dir)
	}
	if got := nearestDir(dir); got != dir {
		t.Errorf("an existing directory is itself: %q", got)
	}
	sp := upgradeSpace(filepath.Join(dir, "upgrade", "releases"), dir, nil)()
	if runtime.GOOS == "linux" && (sp.FreeStore <= 0 || sp.FreeData <= 0) {
		t.Errorf("%+v", sp)
	}
}

// A pod of containerd or CRI-O has neither /.dockerenv nor /run/.containerenv: under Kubernetes the server is an image all the same, or the operator's
// upgrade is refused with NotAllImage on every such cluster (found on kind when the 0.4.0 release candidate was tried).
func TestAServerUnderKubernetesRunsFromAnImage(t *testing.T) {
	none := func(string) bool { return false }
	only := func(want string) func(string) bool { return func(p string) bool { return p == want } }
	for _, tc := range []struct {
		name         string
		orchestrator string
		exists       func(string) bool
		want         bool
	}{
		{"kubernetes without a marker file", "kubernetes", none, true},
		{"docker marker", "", only("/.dockerenv"), true},
		{"podman marker", "docker", only("/run/.containerenv"), true},
		{"a package install", "", none, false},
		{"systemd orchestrator without a marker", "systemd", none, false},
	} {
		if got := fromImageOf(tc.orchestrator, tc.exists); got != tc.want {
			t.Errorf("%s: fromImageOf = %v, want %v", tc.name, got, tc.want)
		}
	}
}
