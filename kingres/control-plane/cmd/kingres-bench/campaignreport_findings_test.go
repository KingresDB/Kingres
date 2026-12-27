// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// The metadata that campaign-run.sh mark_failed really writes (kind is the machine-readable field the report filters on), a violation that is never
// retried away, a failure that is not a violation, and a transient first-read violation (review round 2, N1, N2, N9).
func TestFailedRunsAndTransientFindingsListedFirst(t *testing.T) {
	d := t.TempDir()
	c := filepath.Join(d, "cells", "w9__s2__max")
	ok := "tps\t100\ttx/s\ncheck_violations\t0\tfindings\n"
	put(t, filepath.Join(c, "rep1", "summary.tsv"), ok)
	put(t, filepath.Join(c, "rep1", "meta.json"), `{"valid":true,"reason":""}`)
	// a violation: the orchestrator's meta, a summary with findings
	put(t, filepath.Join(c, "rep2-failed1", "summary.tsv"), "tps\t5\ttx/s\ncheck_violations\t3\tfindings\ncheck_missing_acknowledged\t3\ttx\n")
	put(t, filepath.Join(c, "rep2-failed1", "check.json"), `{"examples":["missing acknowledged transfer 9-1-4"]}`)
	put(t, filepath.Join(c, "rep2-failed1", "meta.json"), `{"valid":false,"kind":"violation","reason":"an invariant of the run was violated: see check.json"}`)
	// a failure that is no violation (the system did not come up)
	put(t, filepath.Join(c, "rep3-failed1", "meta.json"), `{"valid":false,"kind":"failure","reason":"the run failed before it checked anything: see stderr.txt"}`)
	// a valid repetition whose first read-back found a violation that the second did not
	put(t, filepath.Join(c, "rep4", "summary.tsv"), ok+"check_first_read_violations\t2\tfindings\n")
	put(t, filepath.Join(c, "rep4", "meta.json"), `{"valid":true,"reason":""}`)
	// a proof run with a violation is still a finding
	put(t, filepath.Join(c, "rep5", "summary.tsv"), "tps\t7\ttx/s\ncheck_violations\t1\tfindings\n")
	put(t, filepath.Join(c, "rep5", "meta.json"), `{"valid":false,"reason":"proof run on a shared machine"}`)
	// an unfit machine is invalid but no finding about the system
	put(t, filepath.Join(c, "rep6-invalid1", "meta.json"), `{"valid":false,"reason":"another heavy slot was held"}`)
	var b bytes.Buffer
	if err := writeCampaignReport(d, &b); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	head := s[:strings.Index(s, "## w9")]
	for _, want := range []string{"Invalid repetitions: failed runs", "rep2-failed1: invariant violation: check_violations = 3; examples: missing acknowledged transfer 9-1-4",
		"rep3-failed1: the run of this repetition failed", "rep4: the first read-back found 2 violation(s)", "rep5: invariant violation: check_violations = 1"} {
		if !strings.Contains(head, want) {
			t.Errorf("not among the findings above the cells: %q\n%s", want, s)
		}
	}
	if strings.Contains(head, "rep6-invalid1") {
		t.Error("a machine that was not fit is no finding about the system")
	}
	if !strings.Contains(s, "**2 with violations of the invariants**") {
		t.Errorf("the cell heading does not say that it has violations:\n%s", s)
	}
	if strings.Contains(s, "| tps | 3/") || strings.Contains(s, "| 5 | tx/s") || strings.Contains(s, " 7 | ") {
		t.Error("an invalid repetition entered a figure")
	}
}

// The label of the owner's decision of 2026-12-22 belongs to every S2 P4 cell, to the findings of it and to the comparison of the client setups; it is true for the machine.
func TestPatroniP4LabelIsAlwaysPrinted(t *testing.T) {
	d := t.TempDir()
	put(t, filepath.Join(d, "label.txt"), "label: one developer machine, WSL2, not a production benchmark\nproc_version_wsl=yes\nproject_campaign=yes\n")
	ok := "tps\t100\ttx/s\ncheck_violations\t0\tfindings\ncheck_acknowledged_direct\t100\ttx\ncheck_acknowledged_inferred\t2\ttx\ncheck_missing_acknowledged_direct\t0\ttx\ncheck_missing_acknowledged_inferred\t0\ttx\n"
	for _, id := range []string{"w9fo__s2__floor-P4", "w9fo__s2__floor-haproxy-P4", "w9fo__s2__floor-P1", "w9fo__s4__timeout30-P4"} {
		put(t, filepath.Join(d, "cells", id, "rep1", "summary.tsv"), ok)
		put(t, filepath.Join(d, "cells", id, "rep1", "meta.json"), `{"valid":true,"reason":""}`)
	}
	put(t, filepath.Join(d, "cells", "w9fo__s2__floor-P4", "rep2-failed1", "summary.tsv"),
		"check_violations\t8\tfindings\ncheck_missing_acknowledged\t8\ttx\ncheck_acknowledged_direct\t200\ttx\ncheck_acknowledged_inferred\t8\ttx\ncheck_missing_acknowledged_direct\t1\ttx\ncheck_missing_acknowledged_inferred\t7\ttx\n")
	put(t, filepath.Join(d, "cells", "w9fo__s2__floor-P4", "rep2-failed1", "meta.json"), `{"valid":false,"kind":"violation","reason":"x"}`)
	var b bytes.Buffer
	if err := writeCampaignReport(d, &b); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	l := patroniP4Label(machine{wsl: true, project: true})
	// a stranger's run, on WSL2 too, claims nothing about what was not checked there
	for _, m := range []machine{{wsl: true}, {}, {project: true}} {
		if got := patroniP4Label(m); got != "Patroni ran without a watchdog because this harness configures no watchdog. Patroni's documentation says a watchdog is needed to prevent this loss. This result says nothing about Patroni with a watchdog." {
			t.Errorf("the note of another machine: %s", got)
		}
	}
	if n := strings.Count(s, l); n != 4 { // the finding, the comparison and the two cells
		t.Errorf("the label appears %d times, want 4:\n%s", n, s)
	}
	if !strings.HasPrefix(l, "Patroni ran without a watchdog because no /dev/watchdog was available in this WSL2 environment and softdog could not be enabled there.") || strings.Contains(s, "WSL2 has none") {
		t.Error("the watchdog note is not the agreed one")
	}
	for _, want := range []string{
		"| floor-P4 | " + clientDirect + " | 2 | 1 | 300 | 10 | 1 | 7 |",
		"| floor-haproxy-P4 | " + clientHAProxy + " | 1 | 0 | 100 | 2 | 0 | 0 |",
		"Client setup: " + clientHAProxy + ".",
		"| rep2-failed1 | 8 | 1 | 7 |",
		"never server 1",
		"the control plane's leader",
		"the system database",
		"not comparable",
		"outside the two server limits",
		"| repetitions with violations: 1 of 2 | - |",
		"| repetitions with violations: 0 of 1 | - |",
		"is not measured",
		"the server of S2's one primary",
		"S4 is given more total CPU",
		"has not been reviewed by an outside expert",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
}

// Another machine carries its own label: nothing of WSL2 is claimed of a Linux machine.
func TestLabelIsTrueForTheMachine(t *testing.T) {
	d := t.TempDir()
	put(t, filepath.Join(d, "label.txt"), "label: one machine, Linux (not WSL2), not a production benchmark\nproc_version_wsl=no\n")
	put(t, filepath.Join(d, "cells", "w9fo__s2__floor-P4", "rep1", "summary.tsv"), "check_violations\t0\tfindings\n")
	put(t, filepath.Join(d, "cells", "w9fo__s2__floor-P4", "rep1", "meta.json"), `{"valid":true}`)
	put(t, filepath.Join(d, "cells", "w9__s3__max", "rep1", "summary.tsv"), "tps\t1\ttx/s\n")
	put(t, filepath.Join(d, "cells", "w9__s3__max", "rep1", "meta.json"), `{"valid":true}`)
	var b bytes.Buffer
	if err := writeCampaignReport(d, &b); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	if strings.Contains(s, "one developer machine") || strings.Contains(s, "this WSL2 environment") {
		t.Errorf("a WSL2 label on a Linux machine:\n%s", s)
	}
	if n := strings.Count(s, "ne machine, Linux (not WSL2), not a production benchmark"); n < 4 {
		t.Errorf("the label is not beside every table (%d):\n%s", n, s)
	}
	if !strings.Contains(s, "S3 clients connect without TLS") || !strings.Contains(s, "this harness configures no watchdog") {
		t.Errorf("notes missing:\n%s", s)
	}
}

// A yes/no figure and a figure that only some repetitions report are never hidden behind a median; a read-back that failed is a failure, not a violation.
func TestBooleanAndPartialFiguresShowTheirCounts(t *testing.T) {
	d := t.TempDir()
	c := filepath.Join(d, "cells", "w10__s4__weight")
	for i, l := range []string{
		"rebalance_state_is_done\t1\tbool\nredundancy_not_restored\t0\tbool\nredundancy_restored_after_fault\t10\ts\n",
		"rebalance_state_is_done\t1\tbool\nredundancy_not_restored\t0\tbool\nredundancy_restored_after_fault\t30\ts\n",
		"rebalance_state_is_done\t0\tbool\nredundancy_not_restored\t1\tbool\nredundancy_never_degraded\t1\tbool\n",
	} {
		r := filepath.Join(c, "rep"+string(rune('1'+i)))
		put(t, filepath.Join(r, "summary.tsv"), l)
		put(t, filepath.Join(r, "meta.json"), `{"valid":true}`)
	}
	put(t, filepath.Join(c, "rep4-failed1", "summary.tsv"), "check_read_back_error\t1\tbool\n")
	put(t, filepath.Join(c, "rep4-failed1", "meta.json"), `{"valid":false,"kind":"failure","reason":"x"}`)
	var b bytes.Buffer
	if err := writeCampaignReport(d, &b); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{
		"| rebalance_state_is_done | 3/3 | yes in 2 of 3 | 0 | 1 | bool |",
		"| redundancy_not_restored | 3/3 | yes in 1 of 3 | 0 | 1 | bool |",
		"| redundancy_never_degraded | 1/3 | yes in 1 of 3 |",
		"| redundancy_restored_after_fault | 2/3 | 30 | 10 | 30 | s |",
		"rep4-failed1: the read-back failed",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "with violations of the invariants") {
		t.Error("a failed read-back was counted as a violation")
	}
}
