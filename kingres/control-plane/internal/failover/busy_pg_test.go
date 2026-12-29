// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Busy collects the groups of every unfinished task, not of the newest one only, and nothing of a task that ended.
func TestBusyReadsEveryUnfinishedTask(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	s := &Service{Conns: pgConns{in}}
	add := func(kind, state, input string) {
		t.Helper()
		tk, err := task.NewPGStore(conn).Create(ctx, task.Task{Kind: kind, SubjectType: SubjectType, SubjectID: "s-" + state + input, Input: []byte(input), CreatedBy: "tester"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "SET session_replication_role = replica"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "UPDATE kingres_cp.task SET state = $2 WHERE id = $1", tk.ID, state); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, all bool, groups ...int32) {
		t.Helper()
		b, err := s.Busy(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if b.All != all || len(b.groups) != len(groups) {
			t.Fatalf("%s: %+v", what, b)
		}
		for _, g := range groups {
			if !b.Has(g) {
				t.Fatalf("%s: group %d is not busy: %+v", what, g, b)
			}
		}
	}
	check("no task", false)
	add(KindFailover, "failed", `{"mode":"hard","groups":[1]}`)
	add(KindFailover, "done", `{"mode":"hard","groups":[0]}`)
	check("ended tasks", false)
	add(KindFailover, "paused", `{"mode":"hard","groups":[2]}`)
	add(KindFailover, "running", `{"mode":"hard","groups":[4,5]}`)
	add(KindFailover, "pending", `{"mode":"hard","groups":[6]}`)
	check("three tasks", false, 2, 4, 5, 6)
	add(KindRestore, "running", `{"mode":"restore","groups":[7]}`)
	b, err := s.Busy(ctx)
	if err != nil || !b.All || !b.Has(1) {
		t.Fatalf("a restore: %+v %v", b, err)
	}
}
