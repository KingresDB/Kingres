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
