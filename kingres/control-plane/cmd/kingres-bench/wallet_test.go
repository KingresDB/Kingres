// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wallet"
)

// wallet-report on a synthetic run: 10 transfers a second, a hole of three seconds after the event at 20 s.
func TestWalletReport(t *testing.T) {
	dir := t.TempDir()
	const start = int64(1_000_000_000_000)
	if err := writeJSON(filepath.Join(dir, "start.json"), walletRunInfo{StartUnixNs: start, StartUptimeNs: start, Seconds: 60}); err != nil {
		t.Fatal(err)
	}
	var ops []wallet.Op
	for s := int64(0); s < 60; s++ {
		if s >= 20 && s < 23 {
			continue
		}
		for i := int64(0); i < 10; i++ {
			c := s*1e9 + i*1e8 + 5e6
			ops = append(ops, wallet.Op{Ref: fmt.Sprint(s, "-", i), Outcome: wallet.OutcomeOK, Attempts: 1, InvokeNs: c - 3e6, CompleteNs: c, DueNs: c - 3e6})
		}
	}
	if err := writeOps(filepath.Join(dir, "ops.jsonl"), ops); err != nil {
		t.Fatal(err)
	}
	ev := filepath.Join(dir, "events.tsv")
	if err := os.WriteFile(ev, []byte(fmt.Sprintf("change_begin\t%d\nchange_end\t%d\n", start+20_000_000_000, start+30_000_000_000)), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	if rc := cmdWalletReport([]string{"-dir", dir, "-events", ev, "-warmup", "5", "-settle", "5"}, &out, &errw); rc != exitOK {
		t.Fatalf("rc %d: %s", rc, errw.String())
	}
	for _, want := range []string{"before_tps\t10.0\ttx/s", "during_ok\t70\ttx", "after_tps\t10.0\ttx/s", "rate_recovered_after\t3\ts", "rate_never_recovered\t0\tbool", "before_latency_p50\t3.000\tms"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "report.json")); err != nil {
		t.Error(err)
	}
}

// An instant event (a fault): the "during" window runs until the rate is back.
func TestWalletReportInstantEvent(t *testing.T) {
	dir := t.TempDir()
	const start = int64(1_000_000_000_000)
	_ = writeJSON(filepath.Join(dir, "start.json"), walletRunInfo{StartUptimeNs: start, Seconds: 60})
	var ops []wallet.Op
	for s := int64(0); s < 60; s++ {
		if s >= 20 && s < 25 {
			continue
		}
		for i := int64(0); i < 10; i++ {
			c := s*1e9 + i*1e8 + 5e6
			ops = append(ops, wallet.Op{Ref: fmt.Sprint(s, "-", i), Outcome: wallet.OutcomeOK, Attempts: 1, InvokeNs: c - 3e6, CompleteNs: c, DueNs: c - 3e6})
		}
	}
	_ = writeOps(filepath.Join(dir, "ops.jsonl"), ops)
	ev := filepath.Join(dir, "events.tsv")
	_ = os.WriteFile(ev, []byte(fmt.Sprintf("fault\t%d\n", start+20_000_000_000)), 0o644)
	var out, errw bytes.Buffer
	if rc := cmdWalletReport([]string{"-dir", dir, "-events", ev, "-begin", "fault", "-end", "fault", "-warmup", "5", "-settle", "5"}, &out, &errw); rc != exitOK {
		t.Fatalf("rc %d: %s", rc, errw.String())
	}
	for _, want := range []string{"rate_recovered_after\t5\ts", "during_window\t5.0\ts", "during_ok\t0\ttx", "after_tps\t10.0\ttx/s", "first_ok_after_event\t"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
}

// A broken clock must stop the report, not give figures: no start uptime, an event far outside the run, and the failover events.
func TestWalletReportRefusesBrokenClocks(t *testing.T) {
	const start = int64(1_000_000_000_000)
	mk := func(up int64, events string) (string, string) {
		dir := t.TempDir()
		_ = writeJSON(filepath.Join(dir, "start.json"), walletRunInfo{StartUptimeNs: up, Seconds: 30})
		var ops []wallet.Op
		for s := int64(0); s < 30; s++ {
			c := s*1e9 + 5e6
			ops = append(ops, wallet.Op{Ref: fmt.Sprint(s), Outcome: wallet.OutcomeOK, Attempts: 1, InvokeNs: c - 3e6, CompleteNs: c})
		}
		_ = writeOps(filepath.Join(dir, "ops.jsonl"), ops)
		ev := filepath.Join(dir, "events.tsv")
		_ = os.WriteFile(ev, []byte(events), 0o644)
		return dir, ev
	}
	var out, errw bytes.Buffer
	dir, ev := mk(0, fmt.Sprintf("fault\t%d\n", start+15e9))
	if rc := cmdWalletReport([]string{"-dir", dir, "-events", ev, "-begin", "fault", "-warmup", "5"}, &out, &errw); rc == exitOK {
		t.Error("a run without start_uptime_ns was reported")
	}
	dir, ev = mk(start, fmt.Sprintf("fault\t%d\n", start+1e5*1e9))
	if rc := cmdWalletReport([]string{"-dir", dir, "-events", ev, "-begin", "fault", "-warmup", "5"}, &out, &errw); rc == exitOK || !strings.Contains(errw.String(), "clocks") {
		t.Errorf("an event 1e5 s after the run was reported: %s", errw.String())
	}
	// the promotion comes after the repair: a restart in place, not a failover that finished first
	dir, ev = mk(start, fmt.Sprintf("fault\t%d\nrepair\t%d\npromoted\t%d\n", start+10e9, start+14e9, start+20e9))
	out.Reset()
	if rc := cmdWalletReport([]string{"-dir", dir, "-events", ev, "-begin", "fault", "-warmup", "5"}, &out, &errw); rc != exitOK {
		t.Fatalf("rc %d: %s", rc, errw.String())
	}
	for _, want := range []string{"failover_observed\t1\tbool", "promoted_after_fault\t10.00\ts", "repair_before_promotion\t1\tbool"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
}
