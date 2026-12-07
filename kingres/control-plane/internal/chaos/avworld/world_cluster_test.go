// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/avharness"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// TestChaosOnAvWorld is the heavy cluster test of the glue (G1): a short chaos
// run on a real cluster of three servers with a synchronous standby each, on
// the PostgreSQL major of the environment. It forms the cluster, runs the
// register and the other workloads under a schedule of faults that the Tier 0
// rig allows, heals, settles, reads the final state and checks the history. A
// run that ends beyond budget or early is inconclusive and does not fail the
// test; a violation, a fault left applied or a failure of the glue does.
//
//	KINGRESD_BIN, KINGRES_PG_BIN       as for every cluster test
//	KINGRES_CHAOS_MINUTES              the length of the run (default 3)
//	KINGRES_CHAOS_SEED                 the seed (default 4001)
//
// Run it alone: go test -run '^TestChaosOnAvWorld$' ./internal/chaos/avworld
func TestChaosOnAvWorld(t *testing.T) {
	if !avharness.Available() {
		t.Skip("KINGRESD_BIN and KINGRES_PG_BIN are not set")
	}
	minutes, seed := 3.0, uint64(4001)
	if v, err := strconv.ParseFloat(os.Getenv("KINGRES_CHAOS_MINUTES"), 64); err == nil && v > 0 {
		minutes = v
	}
	if v, err := strconv.ParseUint(os.Getenv("KINGRES_CHAOS_SEED"), 10, 64); err == nil {
		seed = v
	}
	w := &World{Log: func(s string) { t.Log(s) }, Sampler: func(string) bench.Sampler { return &chaos.SimSampler{} }}
	cfg := chaos.DefaultRunConfig(chaos.WorldSpec{Major: 0, Root: t.TempDir(), Seed: seed, Groups: 3}, time.Duration(minutes*float64(time.Minute)))
	out, err := chaos.Execute(context.Background(), w, cfg)
	if err != nil {
		t.Fatalf("the run: %v", err)
	}
	class, why := out.Class()
	t.Logf("class %s %s; status %s; applied %d healed %d; ops %d; kinds %v", class, why, out.Status, out.Record.Applied, out.Record.Healed, len(out.History.Ops), out.Check.Kinds())
	if class == "fail" {
		t.Fatalf("finding: %s", why)
	}
	if out.Record.Applied != out.Record.Healed {
		t.Fatalf("a fault was left applied: %d applied, %d healed", out.Record.Applied, out.Record.Healed)
	}
	var ok int
	for _, o := range out.History.Ops {
		if o.Type == chaos.OK {
			ok++
		}
	}
	if ok == 0 {
		t.Fatal("no operation completed ok: the workloads did not run")
	}
}
