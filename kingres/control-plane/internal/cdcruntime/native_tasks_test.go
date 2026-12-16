// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

type runRecs struct {
	*recs
	src     cdcstore.Source
	changes []string
	objects []string
	acks    []string
}

func (r *runRecs) GetSource(context.Context, int64) (cdcstore.Source, error) { return r.src, nil }
func (r *runRecs) Transition(_ context.Context, id int64, req cdcmirror.Request, _ string) (cdcstore.Mirror, error) {
	r.changes = append(r.changes, string(req))
	return r.m[id], nil
}
func (r *runRecs) SystemTransition(_ context.Context, id int64, to cdcmirror.State, code, _ string) (cdcstore.Mirror, error) {
	r.changes = append(r.changes, "system:"+string(to)+":"+code)
	return r.m[id], nil
}
func (r *runRecs) BeginTableSnapshot(_ context.Context, _ int64, s, tb, _ string) error {
	r.changes = append(r.changes, "snapshot:"+s+"."+tb)
	return nil
}
func (r *runRecs) PutObject(_ context.Context, _ int64, side, kind, name, state string) error {
	r.objects = append(r.objects, side+" "+kind+" "+name+" "+state)
	return nil
}

type noSources struct{}

func (noSources) Dialer(context.Context, cdcstore.Mirror) (cdcnative.Dialer, error) {
	return cdcnative.Dialer{}, nil
}

func nativeDriver(state string) (*Driver, *runRecs, *nodes) {
	rr := &runRecs{recs: &recs{m: map[int64]cdcstore.Mirror{4: {ID: 4, SourceID: 1, Database: "d", State: state}},
		tables: []cdcstore.TableRecord{{SourceSchema: "app", SourceTable: "a", TargetSchema: "app", TargetTable: "a", Kind: "distributed", State: "mirrored"}}}, src: cdcstore.Source{Kind: "postgres"}}
	n := &nodes{owners: map[string]string{"app.a": "kingres_mirror_4"}}
	return &Driver{Records: rr, Run: rr, Sources: noSources{}, Nodes: n, ServiceRole: "kingresd"}, rr, n
}

func TestStopKeepGivesTablesToTheRequesterThenDropsProgressAndRoles(t *testing.T) {
	d, rr, n := nativeDriver("stopping")
	if err := d.stopTables(context.Background(), TaskInput{MirrorID: 4, Owner: "alice", Request: map[string]any{"tables": "keep"}}); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(n.routed, "\n")
	for _, want := range []string{"ALTER TABLE", "OWNER TO", "alice", "DELETE FROM kingres_mirror.progress WHERE mirror_id = 4", "DROP TABLE kingres_mirror.progress"} {
		if !strings.Contains(all, want) {
			t.Errorf("the router statements lack %q:\n%s", want, all)
		}
	}
	if len(n.execs["s1"]) == 0 || !strings.Contains(strings.Join(n.execs["s1"], "\n"), "DROP TRIGGER IF EXISTS") || !strings.Contains(strings.Join(n.execs["s2"], "\n"), "DROP ROLE IF EXISTS") {
		t.Errorf("the triggers and the roles go on every server: %v", n.execs)
	}
	if err := d.stopFinish(context.Background(), TaskInput{MirrorID: 4}); err != nil || rr.changes[len(rr.changes)-1] != "system:stopped:stopped" {
		t.Errorf("%v %v", err, rr.changes)
	}
}

func TestStopDropDropsTablesAndKeepNeedsAnOwner(t *testing.T) {
	d, _, n := nativeDriver("stopping")
	if err := d.stopTables(context.Background(), TaskInput{MirrorID: 4, Request: map[string]any{"tables": "keep"}}); err == nil {
		t.Error("keep without a requesting role")
	}
	if err := d.stopTables(context.Background(), TaskInput{MirrorID: 4, Request: map[string]any{"tables": "drop"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(n.routed, "\n"), `DROP TABLE "app"."a"`) {
		t.Errorf("%v", n.routed)
	}
	if err := d.stopTables(context.Background(), TaskInput{MirrorID: 4, Owner: "x", Request: map[string]any{"tables": "burn"}}); err == nil {
		t.Error("an unknown mode")
	}
}

func TestPrepareBeginAndSnapshotBegin(t *testing.T) {
	d, rr, _ := nativeDriver("ready")
	d.startCheck = func(context.Context, cdcstore.Mirror, TaskInput) error { return nil }
	if err := d.prepareBegin(context.Background(), TaskInput{MirrorID: 4}); err != nil || rr.changes[0] != "startCdcMirror" {
		t.Fatalf("%v %v", err, rr.changes)
	}
	d, rr, _ = nativeDriver("preparing")
	if err := d.prepareBegin(context.Background(), TaskInput{MirrorID: 4}); err != nil || len(rr.changes) != 0 {
		t.Fatalf("a task that runs again keeps the state: %v %v", err, rr.changes)
	}
	d, _, _ = nativeDriver("streaming")
	if err := d.prepareBegin(context.Background(), TaskInput{MirrorID: 4}); err == nil {
		t.Fatal("a streaming mirror is not prepared again")
	}
	d, rr, _ = nativeDriver("streaming")
	if err := d.snapshotBegin(context.Background(), TaskInput{MirrorID: 4}); err != nil || rr.changes[0] != "resnapshotCdcMirror" {
		t.Fatalf("%v %v", err, rr.changes)
	}
}

func TestOtherKindsAnswerRunnerUnavailable(t *testing.T) {
	d, rr, _ := nativeDriver("ready")
	d.startCheck = func(context.Context, cdcstore.Mirror, TaskInput) error { return nil }
	rr.src.Kind = "mysql"
	err := d.prepareBegin(context.Background(), TaskInput{MirrorID: 4})
	if p, ok := err.(*problem.Problem); !ok || p.Code != problem.RunnerUnavailable {
		t.Fatalf("%v", err)
	}
	d.Run = nil
	if err := d.prepareBegin(context.Background(), TaskInput{MirrorID: 4}); err == nil {
		t.Fatal("an unwired driver")
	}
}

func TestSnapshotTablesForgetsTheCursorAndDoesNotEmptyTheTargetUnderTheRunningApplier(t *testing.T) {
	d, rr, n := nativeDriver("snapshotting")
	if err := d.snapshotTables(context.Background(), TaskInput{MirrorID: 4, Request: map[string]any{"tables": []string{"app.a"}}}); err != nil {
		t.Fatal(err)
	}
	if len(n.routed) != 1 || strings.Contains(n.routed[0], "TRUNCATE") || !strings.Contains(n.routed[0], "snapshot_cursors") {
		t.Fatalf("%q", n.routed)
	}
	if rr.changes[0] != "snapshot:app.a" {
		t.Fatal(rr.changes)
	}
}

func (r *runRecs) PutPreflight(context.Context, int64, json.RawMessage) error { return nil }

func (r *runRecs) PutAcknowledgements(_ context.Context, _ int64, acks []string) error {
	r.acks = acks
	return nil
}

// The acknowledgements of the start request are recorded in the mirror, so that the start frame of the runner carries them (Oracle's runner refuses a start without
// connector_writes:oracle); found by the end-to-end trial on Oracle.
func TestPrepareRecordsTheAcknowledgementsOfTheStart(t *testing.T) {
	d, rr, _ := nativeDriver("ready")
	d.startCheck = func(context.Context, cdcstore.Mirror, TaskInput) error { return nil }
	if err := d.prepareBegin(context.Background(), TaskInput{MirrorID: 4, Request: map[string]any{"acknowledge": []any{"connector_writes:oracle"}}}); err != nil {
		t.Fatal(err)
	}
	if len(rr.acks) != 1 || rr.acks[0] != "connector_writes:oracle" {
		t.Fatalf("recorded %v", rr.acks)
	}
	d, rr, _ = nativeDriver("ready")
	d.startCheck = func(context.Context, cdcstore.Mirror, TaskInput) error { return nil }
	if err := d.prepareBegin(context.Background(), TaskInput{MirrorID: 4}); err != nil || rr.acks != nil {
		t.Fatalf("nothing to record: %v %v", err, rr.acks)
	}
}

// The end of the last mirror of a database and the prepare of another one order themselves with one advisory lock of the session of the router connection: the drop of
// kingres_mirror.progress can no longer come between the CREATE TABLE and the INSERT of a prepare (the connection of the router runs the statements one by one).
func TestTheDropOfTheProgressTableAndThePrepareShareOneLock(t *testing.T) {
	if cdcnative.ProgressDDL[0] != cdcnative.ProgressLockSQL {
		t.Fatalf("the statements that make the table must start with the lock: %q", cdcnative.ProgressDDL[0])
	}
	d, _, n := nativeDriver("stopping")
	if err := d.stopTables(context.Background(), TaskInput{MirrorID: 4, Owner: "alice", Request: map[string]any{"tables": "keep"}}); err != nil {
		t.Fatal(err)
	}
	at := -1
	for i, s := range n.routed {
		if s == cdcnative.ProgressLockSQL {
			at = i
		}
	}
	if at < 0 || at+2 >= len(n.routed) || !strings.HasPrefix(n.routed[at+1], "DELETE FROM kingres_mirror.progress") || n.routed[at+2] != DropEmptyProgressSQL {
		t.Fatalf("the delete and the drop must follow the lock at once: %v", n.routed)
	}
}
