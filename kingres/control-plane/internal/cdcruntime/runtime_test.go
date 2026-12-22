// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

type recs struct {
	m       map[int64]cdcstore.Mirror
	tables  []cdcstore.TableRecord
	events  []string
	left    int
	deleted []int64
}

func (r *recs) GetMirror(_ context.Context, id int64) (cdcstore.Mirror, error) {
	if m, ok := r.m[id]; ok {
		return m, nil
	}
	return cdcstore.Mirror{}, &cdcstore.Error{Code: cdcstore.CodeNotFound}
}
func (r *recs) ListTables(context.Context, int64) ([]cdcstore.TableRecord, error) {
	return r.tables, nil
}
func (r *recs) ObjectsLeft(context.Context, int64) (int, error) { return r.left, nil }
func (r *recs) DeleteMirror(_ context.Context, id int64) error {
	r.deleted = append(r.deleted, id)
	return nil
}
func (r *recs) AppendEvent(_ context.Context, _ int64, code, _ string, _ any) error {
	r.events = append(r.events, code)
	return nil
}

type nodes struct {
	owners   map[string]string
	execs    map[string][]string
	routed   []string
	routeErr error
}

func (n *nodes) Servers(context.Context, string) ([]string, error) { return []string{"s1", "s2"}, nil }
func (n *nodes) Observe(_ context.Context, _, s string, _ int64, _ []cdcguard.Table) (cdcguard.Obs, error) {
	return cdcguard.Obs{Node: s}, nil
}
func (n *nodes) Router(_ context.Context, _ string, s []string) error {
	n.routed = append(n.routed, s...)
	return n.routeErr
}
func (n *nodes) Exec(_ context.Context, _, s string, q []string) error {
	if n.execs == nil {
		n.execs = map[string][]string{}
	}
	n.execs[s] = append(n.execs[s], q...)
	return nil
}
func (n *nodes) TableOwner(_ context.Context, _, schema, table string) (string, error) {
	return n.owners[schema+"."+table], nil
}

func run(t *testing.T, d *Driver, kind string, in TaskInput) error {
	t.Helper()
	raw, _ := json.Marshal(in)
	for _, def := range Definitions(d) {
		if def.Kind != kind {
			continue
		}
		for _, st := range def.Steps {
			if err := st.Run(context.Background(), &task.Env{Task: task.Task{Input: raw}}); err != nil {
				return err
			}
		}
		return nil
	}
	t.Fatalf("no definition for %s", kind)
	return nil
}

func TestEveryKindIsDefinedAndTheOnesThatNeedTheRunnerSayWhy(t *testing.T) {
	if len(Definitions(nil)) != 12 {
		t.Fatalf("definitions: %d", len(Definitions(nil)))
	}
	for _, def := range Definitions(&Driver{}) {
		if _, ok := steps[def.Kind]; ok {
			continue
		}
		err := run(t, &Driver{}, def.Kind, TaskInput{})
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.RunnerUnavailable {
			t.Errorf("%s: %v", def.Kind, err)
		}
	}
}

func TestRepairAndRelease(t *testing.T) {
	r := &recs{m: map[int64]cdcstore.Mirror{4: {ID: 4, Name: "m", Database: "d", State: "streaming"}, 5: {ID: 5, Name: "act", Database: "d", State: "paused"}},
		tables: []cdcstore.TableRecord{{TargetSchema: "app", TargetTable: "t", Kind: "distributed", State: "mirrored"}}}
	n := &nodes{owners: map[string]string{"app.orphan": "kingres_mirror_9", "app.live": "kingres_mirror_5", "app.plain": "bob"}}
	d := &Driver{Records: r, Nodes: n, ServiceRole: "kingres_service"}
	if err := run(t, d, KindGuardRepair, TaskInput{MirrorID: 4}); err != nil {
		t.Fatal(err)
	}
	if len(n.execs) != 2 || len(n.routed) == 0 || len(r.events) != 1 || r.events[0] != "guard_repaired" {
		t.Errorf("repair: %v %v %v", n.execs, n.routed, r.events)
	}
	// a mirror that has no guard yet cannot be repaired
	r.m[4] = cdcstore.Mirror{ID: 4, Database: "d", State: "draft"}
	if err := run(t, d, KindGuardRepair, TaskInput{MirrorID: 4}); err == nil {
		t.Error("a draft mirror has no guard to repair")
	}
	// release: an orphan table is released, the table of an active mirror and a plain table are refused
	n.execs, n.routed = nil, nil
	if err := run(t, d, KindRelease, TaskInput{Database: "d", Owner: "alice", Tables: []string{"app.orphan"}}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(n.routed, "\n")
	if !strings.Contains(joined, `OWNER TO "alice"`) && !strings.Contains(joined, "OWNER TO alice") {
		t.Errorf("owner: %s", joined)
	}
	if len(n.execs["s1"]) == 0 || len(n.execs["s2"]) == 0 {
		t.Errorf("the triggers are dropped on every server: %v", n.execs)
	}
	for _, tab := range []string{"app.live", "app.plain", "nodot"} {
		if err := run(t, d, KindRelease, TaskInput{Database: "d", Owner: "alice", Tables: []string{tab}}); err == nil {
			t.Errorf("%s must be refused", tab)
		}
	}
	if err := run(t, d, KindRelease, TaskInput{Database: "d", Tables: []string{"app.orphan"}}); err == nil {
		t.Error("a release without an owner role is refused")
	}
}

func TestAbandon(t *testing.T) {
	r := &recs{m: map[int64]cdcstore.Mirror{4: {ID: 4}}}
	d := &Driver{Records: r}
	r.left = 2
	if err := run(t, d, KindAbandon, TaskInput{MirrorID: 4}); err == nil || len(r.deleted) != 0 {
		t.Errorf("objects left must refuse: %v %v", err, r.deleted)
	}
	r.left = 0
	if err := run(t, d, KindAbandon, TaskInput{MirrorID: 4}); err != nil || len(r.deleted) != 1 {
		t.Errorf("abandon: %v %v", err, r.deleted)
	}
}

func TestRuntimeStart(t *testing.T) {
	r := &recs{m: map[int64]cdcstore.Mirror{4: {ID: 4, Database: "d", State: "streaming"}}}
	var got struct {
		kind, subj string
		in         TaskInput
	}
	rt := &Runtime{Records: r, StartFn: func(_ context.Context, kind, _, subj string, in any, _ string) (task.Task, error) {
		got.kind, got.subj, got.in = kind, subj, in.(TaskInput)
		return task.Task{ID: 1, Kind: kind}, nil
	}}
	by := cdcstore.Actor{Name: "alice", OID: 1}
	if _, err := rt.Start(context.Background(), KindGuardRepair, 4, by, nil); err != nil || got.subj != "4" || got.in.Database != "d" {
		t.Errorf("repair: %+v %v", got, err)
	}
	if _, err := rt.Start(context.Background(), KindRelease, 0, by, map[string]any{"databaseName": "d", "tables": []string{"app.t"}}); err != nil || got.subj != "release:d" || got.in.Owner != "alice" {
		t.Errorf("release: %+v %v", got, err)
	}
	if _, err := rt.Start(context.Background(), KindStop, 4, by, map[string]any{"tables": "keep"}); err != nil || got.in.Owner != "alice" || got.subj != "4" {
		t.Errorf("stop: %+v %v", got, err)
	}
	for _, k := range []string{KindPrepare, KindSnapshotTable} {
		if _, err := rt.Start(context.Background(), k, 4, by, nil); err != nil || got.kind != k {
			t.Errorf("%s: %+v %v", k, got, err)
		}
	}
	for _, k := range []string{KindCutoverPlan, KindCutover, KindCutoverCancel, KindFinish} {
		if _, err := rt.Start(context.Background(), k, 4, by, map[string]any{"owner": "bob"}); err != nil || got.kind != k {
			t.Errorf("%s: %+v %v", k, got, err)
		}
	}
	if _, err := rt.Start(context.Background(), KindFinish, 4, by, map[string]any{"owner": "bob"}); err != nil || got.in.Owner != "bob" {
		t.Errorf("finish owner: %+v %v", got, err)
	}
	if _, err := rt.Start(context.Background(), KindCutoverPlan, 4, by, nil); err != nil || got.in.Owner != "alice" {
		t.Errorf("plan owner: %+v %v", got, err)
	}
	if _, err := rt.Servers(context.Background()); err == nil {
		t.Error("servers without a runner")
	}
}

// Only a Debezium kind needs the package: a PostgreSQL source passes with no package anywhere, another kind is refused naming the servers that lack it.
func TestRequireCapabilityOnlyForDebeziumKinds(t *testing.T) {
	r := &Runtime{Capability: func(context.Context) ([]string, error) { return []string{"s2", "s3"}, nil }}
	if err := r.RequireCapability(context.Background(), "postgres"); err != nil {
		t.Fatalf("a postgres source needs no package: %v", err)
	}
	err := r.RequireCapability(context.Background(), "mysql")
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.PackageMissing || !strings.Contains(p.Detail, "s2, s3") {
		t.Fatalf("a mysql source must be refused with package_missing naming the servers: %v", err)
	}
	r.Capability = func(context.Context) ([]string, error) { return nil, nil }
	if err := r.RequireCapability(context.Background(), "mysql"); err != nil {
		t.Fatalf("every server has the package: %v", err)
	}
}

func TestRequireHostOnAKubernetesCluster(t *testing.T) {
	ctx := context.Background()
	if err := (&Runtime{}).RequireHost(ctx, "mysql", false); err != nil {
		t.Fatalf("a plain cluster: %v", err)
	}
	// without the sidecar: a native PostgreSQL mirror is allowed (decision 7), the Debezium kinds are refused
	if err := (&Runtime{Container: true}).RequireHost(ctx, "postgres", false); err != nil {
		t.Fatalf("a PostgreSQL source on a cluster of the chart: %v", err)
	}
	err := (&Runtime{Container: true}).RequireHost(ctx, "mysql", false)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.NotAvailableInContainer {
		t.Fatalf("a cluster of the chart without the sidecar: %v", err)
	}
	// with the sidecar
	if err := (&Runtime{Container: true, Sidecar: true}).RequireHost(ctx, "oracle", false); err != nil {
		t.Fatalf("a cluster of the chart with the sidecar: %v", err)
	}
}

func TestRequireHostRefusesWithoutRunnerMemory(t *testing.T) {
	ctx := context.Background()
	mem := func(free, need int64, known bool) func(context.Context) (int64, int64, bool) {
		return func(context.Context) (int64, int64, bool) { return free, need, known }
	}
	var p *problem.Problem
	err := (&Runtime{FreeMemory: mem(300<<20, 1024<<20, true)}).RequireHost(ctx, "mysql", false)
	if !errors.As(err, &p) || p.Code != problem.RunnerMemoryUnavailable {
		t.Fatalf("not enough memory: %v", err)
	}
	if err := (&Runtime{FreeMemory: mem(0, 1024<<20, false)}).RequireHost(ctx, "mysql", false); err != nil {
		t.Fatalf("unknown memory is not a refusal: %v", err)
	}
	if err := (&Runtime{FreeMemory: mem(300<<20, 1024<<20, true)}).RequireHost(ctx, "postgres", false); err != nil {
		t.Fatalf("a PostgreSQL source needs no runner: %v", err)
	}
	if err := (&Runtime{FreeMemory: mem(2048<<20, 1024<<20, true)}).RequireHost(ctx, "mysql", false); err != nil {
		t.Fatalf("enough memory: %v", err)
	}
}

func TestTestSourceNotesAnUnstableEgressAddressOnKubernetes(t *testing.T) {
	ok := func(context.Context, cdcstore.Source) (api.CdcSourceTest, error) {
		return api.CdcSourceTest{Code: "ok"}, nil
	}
	res, err := (&Runtime{PGTestFn: ok}).TestSource(context.Background(), cdcstore.Source{Kind: "postgres"})
	if err != nil || len(res.Notes) != 0 {
		t.Fatalf("a plain cluster: %+v %v", res, err)
	}
	res, err = (&Runtime{PGTestFn: ok, Container: true}).TestSource(context.Background(), cdcstore.Source{Kind: "postgres"})
	if err != nil || len(res.Notes) != 1 || res.Notes[0] != NoteEgressAddressNotStable {
		t.Fatalf("a cluster of the chart: %+v %v", res, err)
	}
}

func TestRequireHostSkipsTheMemoryOfARunnerThatRunsAlready(t *testing.T) {
	low := func(context.Context) (int64, int64, bool) { return 100 << 20, 1024 << 20, true }
	if err := (&Runtime{FreeMemory: low}).RequireHost(context.Background(), "mysql", true); err != nil {
		t.Fatalf("a start of a mirror whose runner runs: %v", err)
	}
	if err := (&Runtime{FreeMemory: low}).RequireHost(context.Background(), "mysql", false); err == nil {
		t.Fatal("a new runner needs the memory")
	}
}

func TestRequireHostAnswersRunnerUnavailableForADeadSidecar(t *testing.T) {
	r := &Runtime{Container: true, Sidecar: true, Capability: func(context.Context) ([]string, error) { return []string{"db-1"}, nil }}
	var p *problem.Problem
	if err := r.RequireHost(context.Background(), "mysql", false); !errors.As(err, &p) || p.Code != problem.RunnerUnavailable {
		t.Fatalf("a source test with a dead sidecar: %v", err)
	}
	if err := r.RequireHost(context.Background(), "postgres", false); err != nil {
		t.Fatalf("a PostgreSQL source needs no sidecar: %v", err)
	}
	r.Capability = func(context.Context) ([]string, error) { return nil, nil }
	if err := r.RequireHost(context.Background(), "mysql", false); err != nil {
		t.Fatalf("every sidecar ready: %v", err)
	}
}
