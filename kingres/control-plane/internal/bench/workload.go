// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"fmt"
	"sort"
)

// SystemID names a system under test (design section 6.2).
type SystemID string

const (
	S1  SystemID = "S1"  // plain PostgreSQL, one server
	S1b SystemID = "S1b" // the KingresDB build, no KingresDB extension preloaded
	S2  SystemID = "S2"  // PostgreSQL with Patroni and etcd (baseline)
	S3  SystemID = "S3"  // KingresDB, one server
	S4  SystemID = "S4"  // KingresDB cluster, three servers
	S5  SystemID = "S5"  // a third-party sharding extension (after the first campaign)
)

// Size is the data size regime of a workload (decision P17-B4).
type Size string

const (
	// Fits: the data of one server is at most half of shared_buffers.
	Fits Size = "fits"
	// Spills: the data of one server is at least three times its RAM.
	Spills Size = "spills"
	// Tier0: the smoke size of the developer machine; never a figure.
	Tier0 Size = "tier0"
)

// Runner says which program issues the load.
type Runner string

const (
	RunnerPgbench Runner = "pgbench"
	RunnerDriver  Runner = "driver" // the Go driver (reconnecting clients)
	RunnerSQL     Runner = "sql"    // scripted SQL timed by the driver
)

// Workload is one row of the table of design section 8.1.
type Workload struct {
	ID       string
	Dir      string // directory under kingres/bench/workloads
	Name     string
	Priority int // 1 is the core of the first campaign, 2 the rest
	Systems  []SystemID
	// Sizes the workload runs at in the first campaign (decision P17-B4:
	// two sizes only for W1, W2a, W2b, W5 and W6).
	Sizes  []Size
	Writes bool
	Runner Runner
	// Tier0 is true when a smoke run of the workload is allowed on the
	// developer machine.
	Tier0 bool
	// Measured names what the workload measures.
	Measured []string
}

// Workloads is the registry of W1 to W13. The slice is the single source of
// truth for the ids; scripts live under kingres/bench/workloads/<Dir>.
var Workloads = []Workload{
	{ID: "W1", Dir: "w01-single-key", Name: "Single-key reads and writes", Priority: 1,
		Systems: []SystemID{S1, S1b, S2, S3, S4}, Sizes: []Size{Fits, Spills}, Writes: true, Runner: RunnerPgbench, Tier0: true,
		Measured: []string{"throughput", "latency percentiles", "failure rate by class"}},
	{ID: "W2a", Dir: "w02a-tpcb-routed", Name: "Routed transfer mix in the shape of TPC-B", Priority: 1,
		Systems: []SystemID{S1, S1b, S2, S3, S4}, Sizes: []Size{Fits, Spills}, Writes: true, Runner: RunnerPgbench, Tier0: true,
		Measured: []string{"throughput", "latency percentiles", "share of single-group transactions"}},
	{ID: "W2b", Dir: "w02b-order-entry", Name: "Lite order-entry mix in the shape of TPC-C", Priority: 2,
		Systems: []SystemID{S1, S1b, S2, S3, S4}, Sizes: []Size{Fits, Spills}, Writes: true, Runner: RunnerDriver,
		Measured: []string{"throughput", "latency percentiles", "cross-warehouse share"}},
	{ID: "W3", Dir: "w03-multi-group-writes", Name: "Transactions that write in several groups", Priority: 1,
		Systems: []SystemID{S1, S2, S3, S4}, Sizes: []Size{Fits}, Writes: true, Runner: RunnerPgbench,
		Measured: []string{"throughput and latency against the share of remote rows", "cost of two-phase commit"}},
	{ID: "W4", Dir: "w04-joins", Name: "Joins in each path of the shard extension", Priority: 1,
		Systems: []SystemID{S1, S3, S4}, Sizes: []Size{Fits}, Runner: RunnerSQL, Tier0: true,
		Measured: []string{"time of one query alone and at 8 clients per path", "cost of the complete scan"}},
	{ID: "W5", Dir: "w05-analytic-aggregates", Name: "Aggregation, order and limit in the shape of TPC-H", Priority: 1,
		Systems: []SystemID{S1, S2, S3, S4}, Sizes: []Size{Fits, Spills}, Runner: RunnerSQL,
		Measured: []string{"elapsed time per query", "throughput of 4 concurrent streams", "rows moved"}},
	{ID: "W6", Dir: "w06-bulk-load", Name: "Bulk load", Priority: 1,
		Systems: []SystemID{S1, S1b, S2, S3, S4}, Sizes: []Size{Fits, Spills}, Writes: true, Runner: RunnerSQL, Tier0: true,
		Measured: []string{"rows per second", "WAL bytes per row", "time to the first query"}},
	{ID: "W7", Dir: "w07-bucket-moves", Name: "Bucket moves and a rebalance under load", Priority: 1,
		Systems: []SystemID{S4}, Sizes: []Size{Fits}, Writes: true, Runner: RunnerDriver,
		Measured: []string{"WAL bytes of a move", "duration by phase", "effect on foreground latency"}},
	{ID: "W8", Dir: "w08-failover", Name: "A workload through a failover", Priority: 1,
		Systems: []SystemID{S2, S4}, Sizes: []Size{Fits}, Writes: true, Runner: RunnerDriver,
		Measured: []string{"time to recover per mechanism", "writes lost", "errors seen by clients"}},
	{ID: "W9", Dir: "w09-scaling", Name: "Scaling from 1 to N servers", Priority: 2,
		Systems: []SystemID{S3, S4}, Sizes: []Size{Fits}, Writes: true, Runner: RunnerPgbench,
		Measured: []string{"throughput against servers"}},
	{ID: "W10", Dir: "w10-ledger-cost", Name: "The write cost of the ledger", Priority: 2,
		Systems: []SystemID{S1, S3, S4}, Sizes: []Size{Fits}, Writes: true, Runner: RunnerPgbench,
		Measured: []string{"throughput", "WAL bytes per transaction", "ledger_verify time", "size overhead"}},
	{ID: "W11", Dir: "w11-columnar", Name: "Columnar against row storage in isolation", Priority: 2,
		Systems: []SystemID{S1, S3, S4}, Sizes: []Size{Fits}, Runner: RunnerSQL,
		Measured: []string{"elapsed time per shape", "size on disk"}},
	{ID: "W12", Dir: "w12-hybrid", Name: "Hybrid: writes into recent partitions while analytics read old ones", Priority: 2,
		Systems: []SystemID{S3, S4}, Sizes: []Size{Fits}, Writes: true, Runner: RunnerDriver,
		Measured: []string{"write latency", "analytic time"}},
	{ID: "W13", Dir: "w13-sketch-timepart", Name: "Sketch accuracy and speed; time partition policy run", Priority: 2,
		Systems: []SystemID{S3, S4}, Sizes: []Size{Fits}, Runner: RunnerSQL,
		Measured: []string{"sketch error and speed", "policy run time"}},
}

// Lookup returns the workload with the given id.
func Lookup(id string) (Workload, bool) {
	for _, w := range Workloads {
		if w.ID == id {
			return w, true
		}
	}
	return Workload{}, false
}

// RunsOn reports whether the workload is defined for the system.
func (w Workload) RunsOn(s SystemID) bool {
	for _, x := range w.Systems {
		if x == s {
			return true
		}
	}
	return false
}

// HasSize reports whether the workload runs at the size in the first campaign.
func (w Workload) HasSize(sz Size) bool {
	if sz == Tier0 {
		return w.Tier0
	}
	for _, x := range w.Sizes {
		if x == sz {
			return true
		}
	}
	return false
}

// W1Mixes are the read/write mixes of W1 as read weight and write weight
// (design 8.2: 100/0, 90/10 and 0/100).
var W1Mixes = [][2]int{{100, 0}, {90, 10}, {0, 100}}

// ClosedLoopClients is the ladder of the first campaign; FullLadder is the
// ladder of W1 and W2a later (design 8.0).
var (
	ClosedLoopClients = []int{4, 32, 128}
	FullLadder        = []int{1, 4, 16, 64, 128, 256}
)

// OpenLoopShares are the fractions of the lowest closed-loop maximum at which
// the open-loop runs are made (design 8.0).
var OpenLoopShares = []float64{0.5, 0.8}

// OpenLoopRates returns the absolute rates for an open-loop run: the shares of
// the lowest closed-loop maximum among the systems of the comparison set. It
// takes the lowest, not the maximum of the first system, because a replicated
// system can saturate below an unreplicated one.
func OpenLoopRates(maxBySystem map[SystemID]float64) ([]float64, error) {
	if len(maxBySystem) == 0 {
		return nil, fmt.Errorf("open-loop rates: no closed-loop maximum given")
	}
	ids := make([]string, 0, len(maxBySystem))
	for s := range maxBySystem {
		ids = append(ids, string(s))
	}
	sort.Strings(ids)
	lowest := maxBySystem[SystemID(ids[0])]
	for _, id := range ids {
		v := maxBySystem[SystemID(id)]
		if v <= 0 {
			return nil, fmt.Errorf("open-loop rates: closed-loop maximum of %s is %v", id, v)
		}
		if v < lowest {
			lowest = v
		}
	}
	out := make([]float64, len(OpenLoopShares))
	for i, s := range OpenLoopShares {
		out[i] = lowest * s
	}
	return out, nil
}

// Window is the warm-up and measured duration in seconds (design 8.0).
type Window struct {
	WarmupSec  int
	MeasureSec int
}

// WindowFor returns the window of a workload run. A write workload needs at
// least two full checkpoint cycles after the first (checkpoint_timeout is five
// minutes), so 12 minutes measured (15 for spills) after a 10 minute warm-up.
// A read-only workload warms up for 2 minutes (10 for spills) and measures for
// 5 minutes (10 for spills). Tier 0 smoke runs use 30 seconds and are not
// figures.
func WindowFor(w Workload, sz Size) Window {
	if sz == Tier0 {
		return Window{WarmupSec: 5, MeasureSec: 30}
	}
	if w.Writes {
		if sz == Spills {
			return Window{WarmupSec: 600, MeasureSec: 900}
		}
		return Window{WarmupSec: 600, MeasureSec: 720}
	}
	if sz == Spills {
		return Window{WarmupSec: 600, MeasureSec: 600}
	}
	return Window{WarmupSec: 120, MeasureSec: 300}
}

// MinTimedCheckpoints is the number of timed checkpoints a write window must
// contain on every instance (design 8.0).
const MinTimedCheckpoints = 2

// CheckWriteWindow rejects a write run whose measured window held fewer than
// MinTimedCheckpoints timed checkpoints on any instance. timed maps an
// instance name to its count of timed checkpoints inside the window.
func CheckWriteWindow(timed map[string]int) error {
	names := make([]string, 0, len(timed))
	for n := range timed {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if timed[n] < MinTimedCheckpoints {
			return fmt.Errorf("write window rejected: instance %s had %d timed checkpoints, at least %d are required", n, timed[n], MinTimedCheckpoints)
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("write window rejected: no checkpoint counts given")
	}
	return nil
}
