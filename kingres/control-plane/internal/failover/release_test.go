// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// releasingPeers is the world's peers whose standbys-gone call does what the agent of this server does with it: it takes the lost standby out of
// synchronous_standby_names of the primary that runs here.
type releasingPeers struct {
	fpeers
	release func(server, gone string)
}

func (p releasingPeers) StandbysGone(ctx context.Context, server, gone string, ttl time.Duration) error {
	p.release(server, gone)
	return p.fpeers.StandbysGone(ctx, server, gone, ttl)
}

// lostStandbyService is the failover service of the world over a real system database whose only synchronous standby is gone: every commit waits
// until this server declares the standbys of "s1" gone.
func lostStandbyService(t *testing.T, w *world) *Service {
	t.Helper()
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	admin := in.Connect(t, "postgres")
	if _, err := admin.Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	set := func(names string) {
		for _, q := range []string{"ALTER SYSTEM SET synchronous_standby_names = '" + names + "'", "SELECT pg_reload_conf()"} {
			if _, err := admin.Exec(ctx, q); err != nil {
				t.Error(err)
			}
		}
	}
	r := w.runner()
	r.Peers = releasingPeers{fpeers{w}, func(server, gone string) {
		if server == w.self && gone == "s1" {
			set("")
		}
	}}
	eng, err := task.NewEngine(task.NewPGStore(conn), []task.Definition{r.Definition(nil)}, task.Options{Holder: "A", Lease: 30 * time.Second, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	set("ANY 1 (kingres_standby_1)")
	// Before the instance stops, its commits must not wait.
	t.Cleanup(func() { set("") })
	// The run of the task is not part of these tests.
	return &Service{Conns: pgConns{in}, Runner: r, Engine: func() *task.Engine { return eng }, Background: func(func()) {}}
}

// The task of a failover of a vanished server is recorded in a system database that may wait for a synchronous standby on that very server; the step
// that stops the waiting (F0b) is a step of that task. The standbys are declared gone on this server before the task is recorded.
func TestFailoverOfALostServerDoesNotWaitForItsStandbyOfTheSystemDatabase(t *testing.T) {
	for _, c := range []struct {
		name  string
		start func(ctx context.Context, s *Service) error
	}{
		{"automatic", func(ctx context.Context, s *Service) error { _, err := s.StartAutomatic(ctx, "s1"); return err }},
		{"request", func(ctx context.Context, s *Service) error {
			_, _, err := s.Start(ctx, "tester", "s1", Request{Mode: ModeHard, AllowDataLoss: true, ActorIsAdmin: true})
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld()
			s := lostStandbyService(t, w)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			began := time.Now()
			err := c.start(ctx, s)
			if took := time.Since(began); err != nil || took > 10*time.Second || ctx.Err() != nil {
				t.Fatalf("the task was not recorded without waiting: %v after %s (%v)", err, took, w.log)
			}
			if w.index("gone s2 s1") < 0 {
				t.Fatalf("the standbys were not declared gone on this server: %v", w.log)
			}
		})
	}
}

// Nothing is released for a server that is live, for this server, or for a failover that the checks refuse.
func TestReleaseStandbysOnlyForALostServer(t *testing.T) {
	ctx := context.Background()
	w := newWorld()
	s := &Service{Runner: w.runner()}
	w.live["s1"] = "live"
	s.ReleaseStandbys(ctx, "s1")
	s.ReleaseStandbys(ctx, "s2")
	if w.index("gone ") >= 0 {
		t.Fatalf("released for a live server or for this server: %v", w.log)
	}

	w = newWorld()
	w.standbys = nil // no standby can take over: the checks refuse
	s = lostStandbyService(t, w)
	if _, err := s.StartAutomatic(ctx, "s1"); err == nil {
		t.Fatal("the failover of a group with no standby started")
	}
	if w.index("gone ") >= 0 {
		t.Fatalf("released for a failover that was refused: %v", w.log)
	}
}
