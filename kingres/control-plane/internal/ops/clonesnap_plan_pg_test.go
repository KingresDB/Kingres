// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// fakeOthers is a cluster of the servers that the test names; Apply and Register are not used by the plan.
type fakeOthers struct{ ids []string }

func (f fakeOthers) Others(context.Context) ([]OtherServer, error) {
	var out []OtherServer
	for _, id := range f.ids {
		out = append(out, OtherServer{ID: id})
	}
	return out, nil
}
func (fakeOthers) Apply(context.Context, string, string, any) error    { return nil }
func (fakeOthers) Register(context.Context, string, OtherServer) error { return nil }

// fakeReporter answers the storage report of another server, or fails for the servers in down.
type fakeReporter struct {
	down  map[string]bool
	calls []string
}

func (f *fakeReporter) StorageReport(_ context.Context, server, db string) ([]clonesnap.InstanceStorage, error) {
	f.calls = append(f.calls, server+"/"+db)
	if f.down[server] {
		return nil, errors.New("connection refused")
	}
	return []clonesnap.InstanceStorage{planInstance(2, "primary", clonesnap.ShareYes)}, nil
}

func planInstance(id int32, role string, share clonesnap.Share) clonesnap.InstanceStorage {
	return clonesnap.InstanceStorage{InstanceID: id, GroupID: id, Role: role, DeviceID: fmt.Sprintf("dev%d", id), WalDeviceID: fmt.Sprintf("dev%d", id),
		DataDirTotalBytes: 1000 * clonesnap.GiB, DataDirFreeBytes: 800 * clonesnap.GiB, WalDirFreeBytes: 800 * clonesnap.GiB, DatabaseBytes: 10 * clonesnap.GiB,
		FileCopyMethodHasClone: true, FileCopyMethodEffective: "copy", BlocksShare: share, CopyBytesPerSecond: 200 * clonesnap.MiB}
}

// The plan of a clone on a real system database: off is 403, a plan that asks every server, a server that cannot be asked is a refusal and not a skip, a second plan of
// one database within ten seconds is 429 with Retry-After, an unknown database and a snapshot that does not exist are 404, and the values of the request are checked.
func TestIntegrationDatabaseClonePlan(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE "+sysdb.Database); err != nil {
		t.Fatal(err)
	}
	if _, err := sysdb.Migrate(ctx, in.Connect(t, sysdb.Database)); err != nil {
		t.Fatal(err)
	}
	o.databaseNamesOverride = func(context.Context) ([]string, error) { return []string{"shop", "shop2", "shop3", "shop4"}, nil }
	o.storageReportOverride = func(_ context.Context, db string) ([]clonesnap.InstanceStorage, error) {
		return []clonesnap.InstanceStorage{planInstance(1, "primary", clonesnap.ShareNo)}, nil
	}
	rep := &fakeReporter{down: map[string]bool{}}
	o.storageReporterOverride = rep
	o.Fanout = fakeOthers{ids: []string{"b", "c"}}

	// Off by default: 403 clone_snapshot_disabled, and no server is asked.
	if _, err := o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: "shop"}); problemCode(err) != problem.CloneSnapshotDisabled || len(rep.calls) != 0 {
		t.Fatalf("a plan with the part off: %v, %v", err, rep.calls)
	}
	if _, _, err := o.UpdateCloneSnapshotSettings(ctx, clonesnap.Update{Clone: &clonesnap.CloneUpdate{Enabled: boolp(true), MaxStandbyReplaySeconds: intp(3600)}}); err != nil {
		t.Fatal(err)
	}

	// Every server is asked; the plan has the instances of all three, grouped by server, and no refusal.
	p, err := o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Servers) != 3 || p.Servers[0].ServerID != "a" || p.Servers[2].ServerID != "c" || len(p.Refusals) != 0 || p.Mode != "data" || p.Source != "shop" || !p.Closure.WillClose {
		t.Fatalf("the plan: %+v", p)
	}
	if len(rep.calls) != 2 {
		t.Fatalf("the other servers asked: %v", rep.calls)
	}
	if m := p.Servers[1].Instances[0].Method; m != "clone" {
		t.Fatalf("a server whose file system shares blocks clones: %q", m)
	}

	// A second plan of the same database within ten seconds is 429 with Retry-After; another database is not limited.
	_, err = o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: "shop"})
	var pr *problem.Problem
	rec := httptest.NewRecorder()
	if errors.As(err, &pr) {
		problem.Write(rec, "/x", "r1", pr)
	}
	if secs, _ := strconv.Atoi(rec.Header().Get("Retry-After")); problemCode(err) != problem.RateLimited || secs < 1 || secs > int(ClonePlanInterval/time.Second)+1 {
		t.Fatalf("the second plan: %v", err)
	}
	if _, err := o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: "shop2"}); err != nil {
		t.Fatalf("another database: %v", err)
	}

	// A server that cannot be asked is a refusal that names it.
	rep.down["c"] = true
	p, err = o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: "shop3"})
	if err != nil || len(p.Refusals) != 1 || p.Refusals[0].Code != clonesnap.CodeServerUnreachable || p.Refusals[0].ServerID != "c" || len(p.Servers) != 2 {
		t.Fatalf("a server that is down: %+v %v", p.Refusals, err)
	}

	// The request is checked before anything is asked; an unknown database, a protected one and a snapshot that does not exist.
	rep.calls = nil
	if _, err := o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: "shop4", Mode: "everything"}); problemCode(err) != problem.ValidationFailed {
		t.Fatalf("a wrong mode: %v", err)
	}
	if _, err := o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: "shop4", Strategy: "fast"}); problemCode(err) != problem.ValidationFailed {
		t.Fatalf("a wrong strategy: %v", err)
	}
	if _, err := o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: "nothere"}); problemCode(err) != problem.NotFound {
		t.Fatalf("an unknown database: %v", err)
	}
	if _, err := o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: "shop4", From: "snap-1"}); problemCode(err) != problem.NotFound {
		t.Fatalf("a snapshot that does not exist: %v", err)
	}
	if len(rep.calls) != 0 {
		t.Fatalf("a refused request asked a server: %v", rep.calls)
	}
}

// The statements of the storage report on a real instance (PostgreSQL 18 or 19, whichever the test runs against): the size of a database, the value and the offer of
// file_copy_method, no tablespace, no lag on a primary; a database that is not there is an error and a name that is not an identifier never reaches the instance.
func TestIntegrationStorageReportFacts(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	f, err := readDatabaseFacts(ctx, c, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	if f.Bytes <= 0 || (f.Method != "copy" && f.Method != "clone") || f.Tablespace || f.ReplayLag != 0 {
		t.Fatalf("the facts of postgres: %+v", f)
	}
	// 'clone' is offered when the build has it; the value that the instance runs with is one of the offered values.
	if f.Method == "clone" && !f.HasClone {
		t.Fatalf("the instance runs clone and the build does not offer it: %+v", f)
	}
	if _, err := c.Exec(ctx, "CREATE DATABASE factsdb"); err != nil {
		t.Fatal(err)
	}
	g, err := readDatabaseFacts(ctx, c, "factsdb")
	if err != nil || g.Bytes <= 0 || g.Tablespace {
		t.Fatalf("a new database: %+v %v", g, err)
	}
	if _, err := readDatabaseFacts(ctx, c, "no_such_db"); err == nil {
		t.Fatal("a database that is not there must be an error")
	}
	for _, bad := range []string{"", "a b", "x;drop", "Shop"} {
		if _, err := o.StorageReportLocal(ctx, bad); err == nil {
			t.Fatalf("%q reached the instance", bad)
		}
	}
}
