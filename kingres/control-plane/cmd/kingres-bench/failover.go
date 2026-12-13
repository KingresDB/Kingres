// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// The two commands of the failover workload W8 (design 8.1, 12.2, 12.7) against a system that is already running (S2 or S4 of kingres/bench/systems): the
// register workload of the Go driver at a fixed open-loop rate, with the fault injected from outside by kingres/bench/failover.sh, and the reading of the time
// to recover from the history.

// cmdFailoverRun runs the register workload against a DSN, then reads every key back to find acknowledged writes that are gone.
func cmdFailoverRun(args []string, out, errw io.Writer) int {
	fs := newFlags("failover-run", errw)
	dsn := fs.String("dsn", "", "connection string of the clients (several hosts and target_session_attrs=read-write are read by pgx)")
	setup := fs.String("setup-dsn", "", "connection string of the set-up (default: -dsn); S4 needs the map group primary")
	distributed := fs.Bool("distributed", false, "distribute the register table by its key (S3 and S4)")
	clients := fs.Int("clients", 16, "client goroutines")
	writers := fs.Int("writers", 8, "the first clients write, the rest read")
	keys := fs.Int("keys", 64, "number of keys")
	rate := fs.Float64("rate", 20, "operations per second per client, open loop")
	secs := fs.Int("seconds", 90, "duration of the run")
	opTimeout := fs.Duration("op-timeout", 5*time.Second, "timeout of one operation")
	seed := fs.Uint64("seed", 1, "seed")
	histFile := fs.String("history", "", "write the history (JSON lines) here")
	perSecFile := fs.String("per-second", "", "write the per-second counts (M2) here")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dsn == "" {
		fmt.Fprintln(errw, "failover-run: -dsn is required")
		return exitUsage
	}
	if *setup == "" {
		*setup = *dsn
	}
	ctx := context.Background()
	if err := chaos.PgxSetup(ctx, *setup); err != nil {
		fmt.Fprintln(errw, "failover-run: set-up:", err)
		return exitFinding
	}
	if *distributed {
		c, err := pgx.Connect(ctx, *setup)
		if err != nil {
			fmt.Fprintln(errw, "failover-run: set-up:", err)
			return exitFinding
		}
		_, err = c.Exec(ctx, `SELECT kingres.create_distributed_table('bench_reg', 'k')`)
		c.Close(ctx)
		if err != nil {
			fmt.Fprintln(errw, "failover-run: distribute:", err)
			return exitFinding
		}
	}
	rec := chaos.NewRecorder()
	startWall := time.Now()
	cfg := chaos.RegisterConfig{Workload: chaos.WMono, Clients: *clients, Keys: *keys, Writers: *writers, Rate: *rate,
		Duration: time.Duration(*secs) * time.Second, OpTimeout: *opTimeout, Seed: *seed, Host: "bench", Group: 0}
	if err := chaos.RunRegister(ctx, cfg, chaos.PgxDialer(*dsn), rec); err != nil {
		fmt.Fprintln(errw, "failover-run:", err)
		return exitFinding
	}
	h := rec.History(nil)
	// the final read: every key, with patience (the system may still be recovering when the clients stop)
	final := map[string]int64{}
	var readErr error
	for try := 0; try < 60 && len(final) < *keys; try++ {
		readErr = readAll(ctx, *dsn, *keys, final)
		if len(final) < *keys {
			time.Sleep(time.Second)
		}
	}
	maxAcked := map[string]int64{}
	for _, o := range h.Ops {
		if o.Op == "write" && o.Type == chaos.OK && o.Value > maxAcked[o.Key] {
			maxAcked[o.Key] = o.Value
		}
	}
	lost := 0
	var lostKeys []string
	for k, v := range maxAcked {
		if f, ok := final[k]; !ok || f < v {
			lost++
			lostKeys = append(lostKeys, k)
		}
	}
	if *histFile != "" {
		f, err := os.Create(*histFile)
		if err != nil {
			fmt.Fprintln(errw, "failover-run:", err)
			return exitUsage
		}
		err = chaos.WriteHistory(f, h)
		f.Close()
		if err != nil {
			fmt.Fprintln(errw, "failover-run:", err)
			return exitUsage
		}
	}
	if *perSecFile != "" {
		b, _ := json.Marshal(rec.PerSecond())
		if err := os.WriteFile(*perSecFile, b, 0o600); err != nil {
			fmt.Fprintln(errw, "failover-run:", err)
			return exitUsage
		}
	}
	res := map[string]any{"start_unix_ns": startWall.UnixNano(), "seconds": *secs, "operations": len(h.Ops), "keys_read_back": len(final), "lost_acked_writes": lost, "lost_keys": lostKeys}
	if readErr != nil && len(final) < *keys {
		res["final_read_error"] = readErr.Error()
	}
	b, _ := json.Marshal(res)
	fmt.Fprintln(out, string(b))
	if lost > 0 || len(final) < *keys {
		return exitFinding
	}
	return exitOK
}

func readAll(ctx context.Context, dsn string, keys int, final map[string]int64) error {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	rows, err := c.Query(ctx, `SELECT k, v FROM bench_reg`)
	if err != nil {
		return err
	}
	defer rows.Close()
	got := map[string]int64{}
	for rows.Next() {
		var k string
		var v int64
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		got[k] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for k, v := range got {
		final[k] = v
	}
	_ = keys
	return nil
}

// cmdM1 reads the time to recover of one fault from a history written by failover-run. The fault time is given on the wall clock (nanoseconds since the epoch,
// from kingres/bench/failover.sh) together with the start of the run that failover-run printed.
func cmdM1(args []string, out, errw io.Writer) int {
	fs := newFlags("m1", errw)
	file := fs.String("history", "", "history file written by failover-run")
	faultUnix := fs.Int64("fault-unix-ns", 0, "wall time of the fault, nanoseconds since the epoch")
	startUnix := fs.Int64("start-unix-ns", 0, "wall time of the start of the run (printed by failover-run)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *file == "" || *faultUnix == 0 || *startUnix == 0 {
		fmt.Fprintln(errw, "m1: -history, -fault-unix-ns and -start-unix-ns are required")
		return exitUsage
	}
	f, err := os.Open(*file)
	if err != nil {
		fmt.Fprintln(errw, "m1:", err)
		return exitUsage
	}
	defer f.Close()
	h, err := chaos.ReadHistory(f)
	if err != nil {
		fmt.Fprintln(errw, "m1:", err)
		return exitUsage
	}
	r, err := chaos.ComputeM1(h, *faultUnix-*startUnix)
	if err != nil {
		fmt.Fprintln(errw, "m1:", err)
		return exitUsage
	}
	b, _ := json.Marshal(r)
	fmt.Fprintln(out, string(b))
	return exitOK
}
