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
	if strings.Contains(s, "| tps | 100 | 100 | 5 ") || strings.Contains(s, " 7 | ") {
		t.Error("an invalid repetition entered a figure")
	}
}
