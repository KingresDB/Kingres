// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The process-pause nemesis against a database in the mode enforce (design 21.1, the last paragraph, and 9.1): a node whose
// processes are frozen (SIGSTOP) and, for a virtual machine, whose boot clock moves forward while the monotonic clock does
// not. These tests need a build with atomic visibility (P8-1 to P8-3), so they ignore KINGRES_AV_EXPECT: any fractured read is
// a failure. Cluster tests: lanes pt1 and pt2 of the README, one test at a time.

const (
	pauseWindowMS = 300  // kingres_shard.dtx_window
	pauseSlopMS   = 200  // kingres_shard.av_slop
	pauseRetainMS = 4000 // kingres_shard.dtx_member_retention
)

var avCatalogVersion int64

// enableAV does by SQL what the task of kingresd does for the mode: the settings on every node, the mode, the cluster
// state with the hash of the settings in force, every group ready. Same steps as t/AvTest.pm of contrib/kingres_shard.
func enableAV(ctx context.Context, t *testing.T, c *Cluster, mode string) {
	t.Helper()
	conns := make([]*pgx.Conn, len(c.Nodes))
	for i := range c.Nodes {
		conn, err := c.Store.connect(ctx, i)
		if err != nil {
			t.Fatalf("node %d: %v", i, err)
		}
		conns[i] = conn
		defer func() { _ = conn.Close(context.Background()) }()
	}
	exec := func(i int, q string, args ...any) {
		t.Helper()
		if _, err := conns[i].Exec(ctx, q, args...); err != nil {
			t.Fatalf("node %d: %s: %v", i, q, err)
		}
	}
	for i := range conns {
		for _, kv := range []string{
			fmt.Sprintf("kingres_shard.dtx_window = %d", pauseWindowMS),
			fmt.Sprintf("kingres_shard.av_slop = %d", pauseSlopMS),
			fmt.Sprintf("kingres_shard.dtx_member_retention = %d", pauseRetainMS),
			"kingres_shard.dtx_window_action = rollback",
		} {
			exec(i, "ALTER SYSTEM SET "+kv)
		}
		exec(i, "SELECT pg_reload_conf()")
	}
	for i := range conns {
		waitSQL(ctx, t, conns[i], fmt.Sprintf("SELECT dtx_window_ms = %d AND window_action = 'rollback' FROM kingres.av_node_status()", pauseWindowMS))
	}
	avCatalogVersion++
	for i := range conns {
		exec(i, fmt.Sprintf("SELECT kingres.av_set_mode('%s', 'autocommit')", mode))
	}
	for i := range conns {
		var hash string
		if err := conns[i].QueryRow(ctx, `SELECT kingres.internal_av_settings_hash(true, kingres.internal_av_setting('kingres_shard.dtx_window'),
			kingres.internal_av_setting('kingres_shard.av_slop'), kingres.internal_av_setting('kingres_shard.dtx_member_retention'),
			current_setting('kingres_shard.dtx_window_action'))`).Scan(&hash); err != nil {
			t.Fatalf("node %d: settings hash: %v", i, err)
		}
		exec(i, fmt.Sprintf("SELECT kingres.av_push_cluster(true, '%s', %d, 'harness')", hash, avCatalogVersion))
		exec(i, "SELECT kingres.av_set_ready(true, 'harness')")
	}
	for i := range conns {
		waitSQL(ctx, t, conns[i], "SELECT group_ready AND cluster_ready AND ready_age_ms > 250 AND NOT young AND NOT clock_anomaly FROM kingres.av_node_status()")
	}
}

// waitSQL polls a query that returns one boolean until it is true (90 s at most).
func waitSQL(ctx context.Context, t *testing.T, conn *pgx.Conn, q string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	var ok bool
	var err error
	for time.Now().Before(deadline) {
		if err = conn.QueryRow(ctx, q).Scan(&ok); err == nil && ok {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("not true in time: %s (last error %v)", q, err)
}

func shimCluster(t *testing.T) *Cluster {
	c := cluster(t, "shim", Spec{Nodes: 3, TimeShim: true})
	return c
}

// noFracture fails the test on any violation, a fracture included, whatever KINGRES_AV_EXPECT says. Unlike classicOnly it
// accepts more than one final read: under enforce the first final read after a pause can be refused (a young or paused group), and
// Final retries until one succeeds.
func noFracture(t *testing.T, r Result) {
	t.Helper()
	for _, a := range r.Report.Violations {
		if a.Kind != KFractured {
			t.Errorf("violation %s: %s (history %s)", a.Kind, a.Detail, r.History)
		}
	}
	if r.Quiet != nil {
		t.Errorf("the cluster did not become quiet: %v", r.Quiet)
	}
	if r.Report.Stats.WritesOK == 0 || r.Report.Stats.ReadsOK == 0 || r.Report.Stats.FinalReads < 1 {
		t.Errorf("the run did too little: %+v", r.Report.Stats)
	}
	if n := r.Report.Count(KFractured); n != 0 {
		t.Errorf("%d fractured reads with atomic visibility enforced (history %s)", n, r.History)
	}
}

// A paused node is a stalled participant or origin: every stop of the processes lasts longer than dtx_window, so a stop that
// falls inside the write of a commit record (the part that no rule can see, 21.1) makes the transaction's rows older than the
// bound; the rules (the refusal of the origin at the window, the wait of the origin after a slow commit, the whole window as the
// bound of a participant's seed, the readiness of the group) must turn that into an error or a wait, never into a fractured read.
// The pauses are of every kind: one instance, two in turn, an instance whose clocks jump (a suspended machine).
func TestEnforceProcessPauseNoFracture(t *testing.T) {
	c := shimCluster(t)
	ctx := context.Background()
	enableAV(ctx, t, c, "record")
	enableAV(ctx, t, c, "enforce")
	var ns []Nemesis
	for i := range c.Nodes {
		ns = append(ns, c.PauseInstance(i), c.VMPause(i))
	}
	sched := &Schedule{Nemeses: ns, Delay: 3 * time.Second, For: 1500 * time.Millisecond, Every: 2 * time.Second, Sequential: true}
	r := c.RunScenario(t, Scenario{Name: "enforce-process-pause", Schedule: sched, QuietWithin: 5 * time.Minute, Config: Config{
		Writers: 4, Readers: 4, Run: EnvSeconds(60 * time.Second), MinParts: 2, MaxParts: 3, WriteInterval: 5 * time.Millisecond, ReadInterval: 2 * time.Millisecond,
		RetireEvery: 6, ReadWindow: 60, KeysTxs: 8, Seed: 7, OpTimeout: 30 * time.Second,
	}})
	noFracture(t, r)
	if r.Report.Stats.NemesisEvents < 2*len(ns) {
		t.Errorf("only %d nemesis events for %d nemeses", r.Report.Stats.NemesisEvents, len(ns))
	}
	t.Logf("ENFORCE-PAUSE: %d ok reads, %d ok writes, %d multi-group writes, fracture rate %.6f", r.Report.Stats.ReadsOK, r.Report.Stats.WritesOK, r.Report.Stats.MultiGroupWritesOK, r.Report.Stats.FractureRate)
}

// The clock rule (M6, design 1.2 item 9 and 4.1 "Clock"): after a pause of the machine the boot clock has run ahead of the
// monotonic clock; the node must notice (clock_anomaly), a covered statement that includes it must fail instead of trusting the
// ages it measured across the pause, and the node must recover by itself after Wt. This is the test that CLOCK_BOOTTIME
// reports the suspend on the machine of the run (the item "needs verification" of 1.2) and that the divergence is read.
// Mutant m20 (owed, by hand): let kingres_shard_mono_us() read CLOCK_MONOTONIC instead of CLOCK_BOOTTIME: no divergence, so the
// first wait below times out and this test fails.
func TestEnforceVMPauseClockAnomaly(t *testing.T) {
	c := shimCluster(t)
	ctx := context.Background()
	enableAV(ctx, t, c, "record")
	enableAV(ctx, t, c, "enforce")
	victim := 1
	conn0, err := c.Store.connect(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn0.Close(context.Background()) }()
	connV, err := c.Store.connect(ctx, victim)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connV.Close(context.Background()) }()
	covered := "SELECT count(*) FROM public." + TableName
	if _, err := conn0.Exec(ctx, covered); err != nil {
		t.Fatalf("a covered statement before the pause: %v", err)
	}

	nem := c.VMPause(victim)
	if err := nem.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond) // the instance is frozen for this long; its clocks jump by it when it continues
	if err := nem.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nem.Stop(context.Background()) })

	// the node notices (the watcher ticks every few hundred milliseconds)
	deadline := time.Now().Add(20 * time.Second)
	seen := false
	for time.Now().Before(deadline) {
		var anomaly bool
		if err := connV.QueryRow(ctx, "SELECT clock_anomaly FROM kingres.av_node_status()").Scan(&anomaly); err == nil && anomaly {
			seen = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !seen {
		t.Fatalf("the node did not report clock_anomaly after its boot clock ran ahead of its monotonic clock by 2.5 s")
	}
	// a covered statement that includes the node fails while the anomaly lasts, with the evidence-missing or unavailable code
	_, err = conn0.Exec(ctx, covered)
	if err == nil {
		t.Errorf("a covered statement that includes a node with clock_anomaly succeeded")
	} else if !strings.Contains(err.Error(), "KS024") && !strings.Contains(err.Error(), "KS023") {
		t.Errorf("the covered statement failed with %v, want KS023 or KS024", err)
	}
	// and the node recovers by itself: Wt = 2 * (window + slop) = 1 s, young for Wt + window more
	waitSQL(ctx, t, connV, "SELECT NOT clock_anomaly AND NOT young FROM kingres.av_node_status()")
	waitSQL(ctx, t, connV, "SELECT group_ready AND ready_age_ms > 250 FROM kingres.av_node_status()")
	deadline = time.Now().Add(60 * time.Second)
	for {
		if _, err = conn0.Exec(ctx, covered); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the covered statement still fails 60 s after the pause: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
