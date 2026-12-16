// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"strings"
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
	dsn := fs.String("dsn", "", "connection string of the clients (several hosts and the read-write attribute of the target session are read by pgx)")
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
	if err := chaos.RunRegister(ctx, cfg, lbDialer(*dsn), rec); err != nil {
		fmt.Fprintln(errw, "failover-run:", err)
		return exitFinding
	}
	h := rec.History(nil)
	// the final read: every key, with patience (the system may still be recovering when the clients stop)
	final := map[string]int64{}
	var readErr error
	for try := 0; try < 60 && len(final) < *keys; try++ {
		readErr = readAll(ctx, lbHosts(*dsn), *keys, final)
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
	complete := len(final) >= *keys
	var lostKeys []string
	for k, v := range maxAcked {
		if f, ok := final[k]; complete && (!ok || f < v) {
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
	res := map[string]any{"start_unix_ns": startWall.UnixNano(), "seconds": *secs, "operations": len(h.Ops), "keys_read_back": len(final), "lost_acked_writes": lost, "lost_keys": lostKeys, "final_read_complete": complete}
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

func readAll(ctx context.Context, dsns []string, keys int, final map[string]int64) error {
	var err error
	for _, d := range dsns {
		if err = readAllFrom(ctx, d, final); err == nil {
			return nil
		}
	}
	_ = keys
	return err
}

func readAllFrom(ctx context.Context, dsn string, final map[string]int64) error {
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

// lbHosts turns a connection string with several hosts into one single-host string per host, in a random order, and drops load_balance_hosts=random (a libpq
// parameter that pgx would send to the server, which refuses it). One string per host, and not one string with the hosts in a new order, because pgx 5.13 takes
// the password of the .pgpass line of the FIRST host for every fallback host, and every server of S4 has a password of its own.
func lbHosts(dsn string) []string {
	const lb = "load_balance_hosts=random"
	if !strings.Contains(dsn, lb) {
		return []string{dsn} // S2: the hosts stay in one string, so that target_session_attrs=read-write finds the primary
	}
	dsn = strings.ReplaceAll(dsn, "&"+lb, "")
	dsn = strings.ReplaceAll(dsn, lb+"&", "")
	dsn = strings.ReplaceAll(dsn, "?"+lb, "")
	at := strings.LastIndex(dsn, "@")
	if at < 0 {
		return []string{dsn}
	}
	end := len(dsn)
	if i := strings.IndexAny(dsn[at:], "/?"); i >= 0 {
		end = at + i
	}
	hosts := strings.Split(dsn[at+1:end], ",")
	if len(hosts) > 1 {
		rand.Shuffle(len(hosts), func(i, j int) { hosts[i], hosts[j] = hosts[j], hosts[i] })
	}
	out := make([]string, len(hosts))
	for i, h := range hosts {
		out[i] = dsn[:at+1] + h + dsn[end:]
	}
	return out
}

// lbDialer dials the hosts one after the other in a fresh random order and returns the first connection that is made.
func lbDialer(dsn string) chaos.Dialer {
	return func(ctx context.Context) (chaos.Conn, error) {
		var last error
		for _, d := range lbHosts(dsn) {
			c, err := chaos.PgxDialer(d)(ctx)
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}
}
