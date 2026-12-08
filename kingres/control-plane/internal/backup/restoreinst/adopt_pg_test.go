// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// Design 14, the instance directory that is gone (a server that was reinstalled): the whole directory of the instance is removed, the step adopt makes it again from the
// catalogue's answer (the node id, the port and the managed settings), and the restore that follows puts the restored data directory in it as if it had never gone: the
// instance starts, replays to its point, is promoted, and is an instance of the manager again.
func TestRestoreIntoAnInstanceDirectoryThatIsGone(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ref, point, _, _, _, _ := r.fill()
	saved, err := r.in.Manager.Settings(1)
	if err != nil {
		t.Fatal(err)
	}
	r.stop()
	dir, _ := r.in.Manager.Dir(1)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if r.in.Manager.Exists(1) {
		t.Fatal("the instance still exists")
	}
	locate := func(group int) ([]restoreinst.Located, error) {
		role, exists, err := r.in.Manager.RoleOf(1)
		if err != nil || !exists || int(role.Group) != group {
			return nil, err
		}
		return []restoreinst.Located{{ID: 1, Role: role.Role}}, nil
	}
	srv := &restoreinst.Server{Restorer: r.rs, Manager: r.in.Manager, Locate: locate, DataDir: r.stateDr, Name: "s1", BinDir: pgtest.BinDir()}
	step := restoreinst.StepRequest{RestoreID: 7, Group: 0, Lineage: r.lin, Label: ref.Label,
		Target: engine.RecoveryTarget{Kind: engine.TargetName, Value: "rp1", Timeline: 1}, WantLSN: point}

	// without a group on this server and nothing to make it from, the steps still say so
	if _, err := srv.Run(ctx, restoreinst.StepRequest{Step: restoreinst.StepStop, RestoreID: 7, Group: 0}); err != nil {
		t.Fatalf("a stop of a group that has no instance here stops nothing: %v", err)
	}
	if _, err := srv.Run(ctx, restoreinst.StepRequest{Step: restoreinst.StepPrepare, RestoreID: 7, Group: 0, Lineage: r.lin, Label: ref.Label}); !errors.Is(err, restoreinst.ErrNoInstance) {
		t.Fatalf("a restore of a group that has no instance here: %v", err)
	}
	if _, err := srv.Run(ctx, restoreinst.StepRequest{Step: restoreinst.StepAdopt, Group: 0}); !errors.Is(err, restoreinst.ErrNoInstance) {
		t.Fatalf("adopt with nothing to make the instance from: %v", err)
	}

	// adopt: the directory, the marker, the role and the settings, and no pgdata
	step.Step, step.Adopt = restoreinst.StepAdopt, &restoreinst.AdoptRequest{InstanceID: 1, Settings: saved}
	rep, err := srv.Run(ctx, step)
	if err != nil || len(rep.Instances) != 1 || rep.Instances[0] != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if !r.in.Manager.Exists(1) {
		t.Fatal("the instance was not made")
	}
	if role, exists, _ := r.in.Manager.RoleOf(1); !exists || role.Role != instance.RolePrimary || role.Group != 0 || role.Origin != instance.OriginCopy {
		t.Fatalf("role %+v", role)
	}
	data, _ := r.host.DataDir(1)
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("adopt made a data directory: %v", err)
	}
	if mk, err := r.in.Manager.Managed(1); err != nil || mk.Port != saved.Port {
		t.Fatalf("marker %+v %v", mk, err)
	}
	// the step is repeatable, and does not take over a directory that is there
	if rep, err = srv.Run(ctx, step); err != nil || len(rep.Instances) != 1 {
		t.Fatalf("a repeated adopt: %+v %v", rep, err)
	}
	if err := r.in.Manager.Adopt(ctx, instance.AdoptSpec{ID: 1, Group: 0, Role: instance.RolePrimary, Settings: saved}); !errors.Is(err, instance.ErrExists) {
		t.Fatalf("an adopt over a directory that exists: %v", err)
	}

	// the restore that follows is the one of any instance: prepare beside, swap (there is no old directory), replay to the point, promote
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetName, Value: "rp1", Timeline: 1}, point)
	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(data + ".before-restore-7"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an old directory that never was: %v", err)
	}
	if _, err := r.rs.StartPaused(ctx, p); err != nil {
		t.Fatal(err)
	}
	c := r.conn()
	if n := r.count(c); n != 1500 {
		t.Fatalf("at the point the table has %d rows, want 1500", n)
	}
	_ = c.Close(ctx)
	if tli, err := r.rs.Promote(ctx, p); err != nil || tli != 2 {
		t.Fatalf("%d %v", tli, err)
	}
	c = r.conn()
	r.exec(c, `INSERT INTO t SELECT g, 'new' FROM generate_series(5001, 5100) g`)
	if n := r.count(c); n != 1600 {
		t.Fatalf("after the promotion %d rows, want 1600", n)
	}
	_ = c.Close(ctx)
	// the archive is released as for any restored instance, and the instance is the manager's: it stops and starts on its own settings
	if err := r.rs.Settle(ctx, p, r.lin.Ref(), true); err != nil {
		t.Fatal(err)
	}
	if up, err := r.in.Manager.Running(ctx, 1); err != nil || !up {
		t.Fatalf("running %v %v", up, err)
	}
	if err := r.in.Manager.Restart(ctx, 1); err != nil {
		t.Fatalf("the adopted instance does not restart: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "postgresql.conf")); err != nil {
		t.Fatal(err)
	}
	c = r.conn()
	if n := r.count(c); n != 1600 {
		t.Fatalf("after the restart %d rows, want 1600", n)
	}
	_ = c.Close(ctx)
}

// The restore into an instance directory that was made again fails at the replay (before the promotion) and is rolled back locally: there is no old data directory, so the
// restored one is moved aside, the instance is left with no data directory and is not started, and the marks and the marker are lifted.
func TestLocalRollbackOfARestoreIntoAnInstanceDirectoryThatIsGone(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ref, point, _, _, _, _ := r.fill()
	saved, err := r.in.Manager.Settings(1)
	if err != nil {
		t.Fatal(err)
	}
	r.stop()
	dir, _ := r.in.Manager.Dir(1)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := r.in.Manager.Adopt(ctx, instance.AdoptSpec{ID: 1, Group: 0, Role: instance.RolePrimary, Settings: saved}); err != nil {
		t.Fatal(err)
	}
	data, _ := r.host.DataDir(1)
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetName, Value: "rp1", Timeline: 1}, point)
	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := r.in.Manager.SetRestoring(1, 7); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rs.StartPaused(ctx, p); err != nil {
		t.Fatal(err)
	}
	r.writeJournalOf(7, "instance")
	rep, err := r.localRollback(7)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.PutBack) != 1 || len(rep.Instances) != 1 {
		t.Fatalf("report %+v", rep)
	}
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the restored directory is still the data directory: %v", err)
	}
	if _, err := os.Stat(data + ".failed-restore-7"); err != nil {
		t.Fatalf("the restored directory was not kept for the inspection: %v", err)
	}
	if up, err := r.host.Running(ctx, 1); err != nil || up {
		t.Fatalf("an instance with no data directory runs: %v %v", up, err)
	}
	if _, ok := r.in.Manager.Restoring(1); ok {
		t.Fatal("the restoring mark is still on the instance")
	}
	if _, ok, _ := restorestate.ReadMarker(r.stateDr); ok {
		t.Fatal("the marker is still there")
	}
	// a run after the end changes nothing
	if rep, err := r.localRollback(7); err != nil || !rep.AlreadyDone {
		t.Fatalf("a run after the end: %+v %v", rep, err)
	}
}
