// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// cloneRunLimit is the time that a test gives a clone to end. A real clone on these instances takes seconds; a task that is tried again for ever (a step that cannot succeed
// and is not given up) is a failure of the test after this time and not a hang of the run.
const cloneRunLimit = 2 * time.Minute

// A task that fails after the names are taken and before the commit mark (the lease is lost, kingresd is stopped, a step after the rename fails) must put the names back:
// the final name is free on every group, no private copy is left, the registry row and the settings of the clone are gone, the history says failed, and the source is open.
// This is the OnFail hook of the clone (10.2: before the point of no return nothing is left). The step that fails stands for the lost lease.
func TestIntegrationCloneFailureAfterTheRenamePutsTheNamesBack(t *testing.T) {
	c := newCloneCluster(t)
	ctx := context.Background()
	def := c.o.cloneDefinition()
	var steps []task.Step
	for _, s := range def.Steps {
		steps = append(steps, s)
		if s.Name == stepCloneRename {
			break
		}
	}
	taken := false
	steps = append(steps, task.Step{Name: "The lease is lost", Run: func(ctx context.Context, env *task.Env) error {
		// The names are taken on both groups at this moment, and the commit mark is not written: this is the window of the test.
		for id, in := range c.in {
			_, _, comment, ok := dbRow(t, in.Connect(t, "postgres"), "shop_clone")
			if !ok || comment == "" {
				t.Errorf("instance %d: the final name is not taken before the failure (%v %q)", id, ok, comment)
			}
		}
		taken = true
		return errors.New("the lease was lost")
	}})
	def.Steps = steps
	eng, err := task.NewEngine(task.NewMemStore(), []task.Definition{def, c.o.reopenDefinition()}, task.Options{Holder: "h", Lease: time.Minute, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	c.o.SetEngine(eng)
	c.eng = eng

	tk := c.run(c.input())
	if tk.State != task.Failed || !taken {
		t.Fatalf("the clone that loses its lease after the rename: %s taken %v %+v", tk.State, taken, tk.Error)
	}
	if tk.Mark != "" {
		t.Fatalf("a commit mark was written: %q", tk.Mark)
	}
	for id, in := range c.in {
		if _, _, _, ok := dbRow(t, in.Connect(t, "postgres"), "shop_clone"); ok {
			t.Errorf("instance %d: the final name is still taken after the failure", id)
		}
	}
	c.noPrivateLeft()
	c.requireOpen("after a failure between the rename and the commit")
	sys := c.in[11].Connect(t, sysdb.Database)
	var n int
	_ = sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.database_setting WHERE database_name = 'shop_clone'`).Scan(&n)
	if n != 0 {
		t.Error("the registry row of the clone is left")
	}
	_ = sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.config_value WHERE level = 'database' AND scope_id = 'shop_clone'`).Scan(&n)
	if n != 0 {
		t.Error("the configuration rows of the clone are left")
	}
	var state string
	if err := sys.QueryRow(ctx, `SELECT state FROM kingres_cp.db_clone ORDER BY id DESC LIMIT 1`).Scan(&state); err != nil || state != "failed" {
		t.Errorf("db_clone after the failure: %q %v", state, err)
	}
}

// A database of the final name that is not the clone's own is never taken for it. The rename of the group that has one fails the task, the other group's rename is put
// back, the foreign database is untouched. If the rename accepted any database at the final name the clone would go on, the opening would be refused for ever and the step
// would be tried again without end: the task here has a time of its own, so that case is a clean failure of this test (the run ends after cloneRunLimit and says so).
func TestIntegrationCloneNeverTakesAForeignDatabaseForItsOwnRename(t *testing.T) {
	c := newCloneCluster(t)
	// The foreign databases: one that has no comment, and one that has a comment that is another task's marker.
	exec1(t, c.in[12].Connect(t, "postgres"), `CREATE DATABASE shop_clone`)
	exec1(t, c.in[12].Connect(t, "postgres"), `COMMENT ON DATABASE shop_clone IS 'kingres-clone:1_aaaaaaaaaaaa'`)
	tk := c.run(c.input())
	if tk.State != task.Failed {
		t.Fatalf("a final name that belongs to another database: %s %+v", tk.State, tk.Error)
	}
	_, _, comment, ok := dbRow(t, c.in[12].Connect(t, "postgres"), "shop_clone")
	if !ok || comment != "kingres-clone:1_aaaaaaaaaaaa" {
		t.Errorf("the foreign database was changed: %v %q", ok, comment)
	}
	if _, _, _, ok := dbRow(t, c.in[11].Connect(t, "postgres"), "shop_clone"); ok {
		t.Error("the rename of the other group was not put back")
	}
	c.noPrivateLeft()
	c.requireOpen("after a rename that met a foreign database")
}
