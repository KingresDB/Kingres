// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wallet"
)

// The two commands of the transfer workload W9 (issue 119): wallet-run sets up the tables, drives the clients, reads everything back and checks the
// invariants; wallet-report cuts a finished run into the windows around an event (a failover, a weight change, a joined server) and measures the recovery.

type walletRunInfo struct {
	RunID         string  `json:"run_id"`
	StartUnixNs   int64   `json:"start_unix_ns"`
	StartUptimeNs int64   `json:"start_uptime_ns"`
	Seconds       int     `json:"seconds"`
	Wallets       int     `json:"wallets"`
	Initial       int64   `json:"initial"`
	Clients       int     `json:"clients"`
	RatePerCl     float64 `json:"rate_per_client"`
	Seed          uint64  `json:"seed"`
	Distributed   bool    `json:"distributed"`
	Buckets       int     `json:"buckets"`
}

func cmdWalletRun(args []string, out, errw io.Writer) int {
	fs := newFlags("wallet-run", errw)
	dsn := fs.String("dsn", "", "connection string of the clients (several hosts: pgx or load_balance_hosts=random, as failover-run)")
	setup := fs.String("setup-dsn", "", "connection string of the set-up and of the read-back (default: -dsn); S4 needs the map group primary")
	distributed := fs.Bool("distributed", false, "distribute the tables (S3 and S4)")
	buckets := fs.Int("buckets", 0, "bucket count of the distributed tables (0: the default of the database)")
	wallets := fs.Int("wallets", 1200, "number of wallets")
	initial := fs.Int64("initial", 1000, "initial balance of every wallet")
	clients := fs.Int("clients", 8, "client goroutines")
	rate := fs.Float64("rate", 20, "transfers per second per client, open loop (0: closed loop)")
	secs := fs.Int("seconds", 60, "duration of the load")
	opTimeout := fs.Duration("op-timeout", 5*time.Second, "timeout of one attempt")
	attempts := fs.Int("attempts", 3, "attempts per transfer, the first included")
	seed := fs.Uint64("seed", 1, "seed")
	runID := fs.String("run-id", "", "part of every transfer reference (default: random); a stale load of another run cannot then pass for this one")
	dir := fs.String("out", "", "directory of the results (ops.jsonl, start.json, run.json, check.json, summary.tsv)")
	stopFile := fs.String("stop-file", "", "end the load (gracefully) when this file exists; -seconds is then the longest the load may run")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dsn == "" || *dir == "" {
		fmt.Fprintln(errw, "wallet-run: -dsn and -out are required")
		return exitUsage
	}
	if *setup == "" {
		*setup = *dsn
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		fmt.Fprintln(errw, "wallet-run:", err)
		return exitUsage
	}
	ctx := context.Background()
	if err := wallet.Setup(ctx, *setup, *wallets, *initial, *distributed, *buckets); err != nil {
		fmt.Fprintln(errw, "wallet-run: set-up:", err)
		return exitFinding
	}
	if *runID == "" {
		*runID = fmt.Sprintf("%06x", uint32(time.Now().UnixNano())&0xffffff)
	}
	start := time.Now()
	info := walletRunInfo{RunID: *runID, StartUnixNs: start.UnixNano(), StartUptimeNs: uptimeNs(), Seconds: *secs, Wallets: *wallets, Initial: *initial, Clients: *clients, RatePerCl: *rate, Seed: *seed,
		Distributed: *distributed, Buckets: *buckets}
	if err := writeJSON(filepath.Join(*dir, "start.json"), info); err != nil { // the scripts read the start of the clock while the load runs
		fmt.Fprintln(errw, "wallet-run:", err)
		return exitUsage
	}
	stop := make(chan struct{})
	if *stopFile != "" {
		go func() {
			for {
				if _, err := os.Stat(*stopFile); err == nil {
					close(stop)
					return
				}
				time.Sleep(200 * time.Millisecond)
			}
		}()
	}
	cfg := wallet.Config{Stop: stop, Wallets: *wallets, Clients: *clients, Rate: *rate, Duration: time.Duration(*secs) * time.Second, OpTimeout: *opTimeout,
		MaxAttempts: *attempts, Seed: *seed, RunID: *runID}
	ops, err := wallet.Run(ctx, cfg, walletDialer(*dsn), start)
	if err != nil {
		fmt.Fprintln(errw, "wallet-run:", err)
		return exitFinding
	}
	endNs := int64(time.Since(start))
	if err := writeOps(filepath.Join(*dir, "ops.jsonl"), ops); err != nil {
		fmt.Fprintln(errw, "wallet-run:", err)
		return exitUsage
	}
	// the read-back, with patience: the system may still be recovering when the clients stop
	var rows []wallet.Row
	var bal map[int64]int64
	var readErr error
	for try := 0; try < 90; try++ {
		rows, bal, readErr = readBackAny(ctx, *setup)
		if readErr == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if readErr != nil {
		fmt.Fprintln(errw, "wallet-run: read-back:", readErr)
		_ = writeJSON(filepath.Join(*dir, "run.json"), map[string]any{"start_unix_ns": info.StartUnixNs, "end_ns": endNs, "read_back_error": readErr.Error()})
		return exitFinding
	}
	res := wallet.Check(ops, rows, bal, *wallets, *initial)
	_ = writeJSON(filepath.Join(*dir, "check.json"), res)
	_ = writeJSON(filepath.Join(*dir, "run.json"), map[string]any{"start_unix_ns": info.StartUnixNs, "end_ns": endNs, "transfers": len(ops)})
	whole := wallet.Window(ops, "whole", 0, endNs+1)
	lines := whole.Lines("")
	lines = append(lines, fmt.Sprintf("check_violations\t%d\tfindings", res.Violations()), fmt.Sprintf("check_acknowledged\t%d\ttx", res.Acknowledged),
		fmt.Sprintf("check_unknown\t%d\ttx", res.Unknown), fmt.Sprintf("check_duplicate_refs\t%d\trefs", res.DuplicateRefs),
		fmt.Sprintf("check_missing_acknowledged\t%d\ttx", res.MissingAcknowledged), fmt.Sprintf("check_wrong_balances\t%d\twallets", res.WrongBalances),
		fmt.Sprintf("check_total_mismatch\t%d\tbool", b2i(res.TotalMismatch)))
	if err := os.WriteFile(filepath.Join(*dir, "summary.tsv"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		fmt.Fprintln(errw, "wallet-run:", err)
		return exitUsage
	}
	b, _ := json.Marshal(res)
	fmt.Fprintln(out, string(b))
	if res.Violations() > 0 {
		return exitFinding
	}
	return exitOK
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// readBackAny reads the tables through the first host of the string that answers (the read-back is one query set; a load-balanced string is cut as for the clients).
func readBackAny(ctx context.Context, dsn string) ([]wallet.Row, map[int64]int64, error) {
	var last error
	for _, d := range lbHosts(dsn) {
		rows, bal, err := wallet.ReadBack(ctx, d)
		if err == nil {
			return rows, bal, nil
		}
		last = err
	}
	return nil, nil, last
}

func walletDialer(dsn string) wallet.Dialer {
	return func(ctx context.Context) (wallet.Conn, error) {
		var last error
		for _, d := range lbHosts(dsn) {
			c, err := wallet.PgxDialer(d)(ctx)
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}
}

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func writeOps(path string, ops []wallet.Op) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, o := range ops {
		if err := enc.Encode(o); err != nil {
			f.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func readOps(path string) ([]wallet.Op, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var ops []wallet.Op
	dec := json.NewDecoder(bufio.NewReader(f))
	for dec.More() {
		var o wallet.Op
		if err := dec.Decode(&o); err != nil {
			return nil, err
		}
		ops = append(ops, o)
	}
	return ops, nil
}

// readEvents reads "name<TAB>uptime_ns" lines: the scripts take them from /proc/uptime, the clock that the load itself runs on (the wall clock of a WSL2 machine is slewed and moved, a run found it 5 percent fast against the monotonic clock, so wall-clock events cannot be placed in the load's own time).
func readEvents(path string, startUnixNs int64) (map[string]int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ev := map[string]int64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Split(strings.TrimSpace(sc.Text()), "\t")
		if len(p) != 2 {
			continue
		}
		ns, err := strconv.ParseInt(p[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("event %q: %w", p[0], err)
		}
		ev[p[0]] = ns - startUnixNs
	}
	return ev, sc.Err()
}

// cmdWalletReport writes report.json and summary-phases.tsv in the directory of a run: the figures of the window before the first event, between the
// first and the last, and after the last, and the recovery after the first event.
func cmdWalletReport(args []string, out, errw io.Writer) int {
	fs := newFlags("wallet-report", errw)
	dir := fs.String("dir", "", "directory of a finished wallet-run")
	events := fs.String("events", "", "file with one 'name<TAB>uptime_ns' line per event (uptime in nanoseconds, from /proc/uptime)")
	begin := fs.String("begin", "change_begin", "the event that opens the 'during' window")
	end := fs.String("end", "change_end", "the event that closes it (default: the same as -begin, an instant event such as a fault)")
	warmup := fs.Int("warmup", 10, "seconds at the start of the run that belong to no window")
	tag := fs.String("tag", "", "suffix of the output files (summary-phases<tag>.tsv, report<tag>.json), for a second cut of the same run")
	settle := fs.Int("settle", 10, "seconds after the closing event that belong to no window ('after' starts later)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dir == "" || *events == "" {
		fmt.Fprintln(errw, "wallet-report: -dir and -events are required")
		return exitUsage
	}
	var info walletRunInfo
	b, err := os.ReadFile(filepath.Join(*dir, "start.json"))
	if err == nil {
		err = json.Unmarshal(b, &info)
	}
	if err != nil {
		fmt.Fprintln(errw, "wallet-report:", err)
		return exitUsage
	}
	ops, err := readOps(filepath.Join(*dir, "ops.jsonl"))
	if err != nil {
		fmt.Fprintln(errw, "wallet-report:", err)
		return exitUsage
	}
	ev, err := readEvents(*events, info.StartUptimeNs)
	if err != nil {
		fmt.Fprintln(errw, "wallet-report:", err)
		return exitUsage
	}
	bg, ok := ev[*begin]
	if !ok {
		fmt.Fprintf(errw, "wallet-report: no event %q in %s\n", *begin, *events)
		return exitUsage
	}
	en := bg
	if *end != "" && *end != *begin {
		if v, ok := ev[*end]; ok {
			en = v
		} else {
			fmt.Fprintf(errw, "wallet-report: no event %q in %s (the window ends at the begin event)\n", *end, *events)
		}
	}
	endNs := int64(0)
	var ri struct {
		EndNs int64 `json:"end_ns"`
	}
	if b, err := os.ReadFile(filepath.Join(*dir, "run.json")); err == nil && json.Unmarshal(b, &ri) == nil {
		endNs = ri.EndNs
	}
	for _, o := range ops {
		if o.CompleteNs > endNs {
			endNs = o.CompleteNs
		}
	}
	w0 := int64(*warmup) * 1e9
	rec := wallet.Recover(ops, w0, bg, endNs)
	if en == bg { // an instant (a fault): the "during" window lasts until the acknowledged rate is back, at least a second
		switch {
		case rec.NeverRecovered:
			en = endNs
		case rec.RecoveredAfterS < 1:
			en = bg + 1e9
		default:
			en = bg + int64(rec.RecoveredAfterS*1e9)
		}
	}
	before := wallet.Window(ops, "before", w0, bg)
	during := wallet.Window(ops, "during", bg, en)
	after := wallet.Window(ops, "after", en+int64(*settle)*1e9, endNs+1)
	var lines []string
	for _, p := range []wallet.Phase{before, during, after} {
		lines = append(lines, p.Lines(p.Name+"_")...)
	}
	lines = append(lines,
		fmt.Sprintf("during_window\t%.1f\ts", float64(en-bg)/1e9),
		fmt.Sprintf("first_ok_after_event\t%.1f\tms", rec.FirstOKAfterMs),
		fmt.Sprintf("first_ok_after_outage\t%.1f\tms", rec.OutageEndMs),
		fmt.Sprintf("longest_gap_without_ok\t%.1f\tms", rec.LongestGapMs),
		fmt.Sprintf("rate_recovered_after\t%.0f\ts", rec.RecoveredAfterS),
		fmt.Sprintf("rate_never_recovered\t%d\tbool", b2i(rec.NeverRecovered)))
	for name, ns := range ev {
		lines = append(lines, fmt.Sprintf("event_%s_at\t%.3f\ts", name, float64(ns)/1e9))
	}
	if err := os.WriteFile(filepath.Join(*dir, "summary-phases"+*tag+".tsv"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		fmt.Fprintln(errw, "wallet-report:", err)
		return exitUsage
	}
	_ = writeJSON(filepath.Join(*dir, "report"+*tag+".json"), map[string]any{"before": before, "during": during, "after": after, "recovery": rec, "events_ns": ev})
	fmt.Fprintln(out, strings.Join(lines, "\n"))
	return exitOK
}

// uptimeNs reads /proc/uptime (the whole machine's clock, the same file the scripts read for their events) in nanoseconds, 0 when it cannot be read.
func uptimeNs() int64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0
	}
	return int64(v * 1e9)
}
