// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

type pgConns struct{ in *pgtest.Instance }

func (c pgConns) ServiceConn(ctx context.Context, db string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(c.in.DSN(db))
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, cfg)
}

// PausedTasks lists the paused tasks of the failover kinds with their detail and the time of the pause, and nothing else.
func TestPausedTasksReadsThePausedFailoversOnly(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	d := task.Definition{Kind: KindFailover, Steps: []task.Step{{Name: "s", Run: func(context.Context, *task.Env) error {
		return &task.PauseError{Reason: "could not connect to node 6", Transient: true}
	}}}}
	eng, err := task.NewEngine(task.NewPGStore(conn), []task.Definition{d}, task.Options{Holder: "A", Lease: 30e9})
	if err != nil {
		t.Fatal(err)
	}
	tk, err := eng.Submit(ctx, KindFailover, task.Subject{Type: SubjectType, ID: "s1"}, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{Conns: pgConns{in}, Engine: func() *task.Engine { return eng }}
	if got, err := s.PausedTasks(ctx); err != nil || len(got) != 0 {
		t.Fatalf("a pending task: %v %v", got, err)
	}
	if ran, err := eng.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("%v %v", ran, err)
	}
	got, err := s.PausedTasks(ctx)
	if err != nil || len(got) != 1 || got[0].ID != tk.ID || got[0].Server != "s1" || !task.IsTransientPause(got[0].Detail) || got[0].PausedAt.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
}
