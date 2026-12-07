// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Scenario is one run: a workload, a nemesis schedule beside it, a quiet period, a final read, a check.
type Scenario struct {
	Name     string
	Config   Config
	Schedule *Schedule // nil: no faults
	Options  Options
	// QuietWithin is how long Quiesce may take to resolve prepared transactions (default 3 minutes).
	QuietWithin time.Duration
}

// Result of a scenario.
type Result struct {
	Report  *Report
	Summary Summary
	History string // path of the history file
	Quiet   error  // not nil when the cluster did not become quiet (prepared transactions were left)
}

// EnvSeconds returns KINGRES_AV_SECONDS (the length of the workload of one scenario) or def.
func EnvSeconds(def time.Duration) time.Duration {
	if v, err := strconv.Atoi(os.Getenv("KINGRES_AV_SECONDS")); err == nil && v > 0 {
		return time.Duration(v) * time.Second
	}
	return def
}

// RunScenario runs the scenario on the cluster and returns the checked result; the history is written next to the
// cluster's files (or into KINGRES_AV_HISTORY_DIR) and its path is logged.
func (c *Cluster) RunScenario(t testing.TB, sc Scenario) Result {
	t.Helper()
	dir := os.Getenv("KINGRES_AV_HISTORY_DIR")
	if dir == "" {
		dir = c.Root
	}
	path := filepath.Join(dir, fmt.Sprintf("avhistory-%s-%d.jsonl", sc.Name, time.Now().Unix()))
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := c.ResetTable(context.Background()); err != nil {
		t.Fatalf("emptying the table before the scenario: %v", err)
	}
	rec := NewRecorder(f)
	if sc.QuietWithin == 0 {
		sc.QuietWithin = 3 * time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sampleCtx, stopSampling := context.WithCancel(context.Background())
	samples := c.SamplePrepared(sampleCtx, rec)
	var wg sync.WaitGroup
	if sc.Schedule != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sc.Schedule.Run(ctx, rec)
		}()
	}
	sum, err := Run(ctx, c.Store, c.Layout, rec, sc.Config)
	cancel() // the schedule heals what is in force and returns
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	quiet := c.Quiesce(context.Background(), sc.QuietWithin)
	if quiet != nil {
		note(rec, "quiesce", quiet.Error())
	}
	if err := Final(context.Background(), c.Store, rec, sc.Config.Writers+sc.Config.Readers, 3*time.Minute); err != nil {
		t.Fatalf("%v\n%s", err, c.Dump())
	}
	stopSampling()
	samples.Wait()
	_ = rec.Flush()
	rep := Check(rec.Events(), sc.Options)
	t.Logf("scenario %s: %+v\nhistory: %s\n%s", sc.Name, sum, path, rep)
	if classicViolation(rep) {
		var sb strings.Builder
		explainStale(&sb, rec.Events(), rep)
		if sb.Len() > 0 {
			t.Logf("%s", sb.String())
		}
		t.Logf("logs of the nodes kept in %s", c.SaveLogs(dir, strings.TrimSuffix(filepath.Base(path), ".jsonl")))
	}
	return Result{Report: rep, Summary: sum, History: path, Quiet: quiet}
}
