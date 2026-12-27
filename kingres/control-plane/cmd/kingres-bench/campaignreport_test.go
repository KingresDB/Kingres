// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCampaignReport(t *testing.T) {
	d := t.TempDir()
	put(t, filepath.Join(d, "label.txt"), "cpu: test\n")
	for i, tps := range []string{"100", "300", "200"} {
		put(t, filepath.Join(d, "cells", "w1__s1__rows5M", "rep"+string(rune('1'+i)), "summary.tsv"), "tps\t"+tps+"\ttx/s\n")
		put(t, filepath.Join(d, "cells", "w1__s1__rows5M", "rep"+string(rune('1'+i)), "meta.json"), `{"valid":true,"reason":""}`)
	}
	put(t, filepath.Join(d, "cells", "w1__s1__rows5M", "rep4", "summary.tsv"), "tps\t9999\ttx/s\n")
	put(t, filepath.Join(d, "cells", "w1__s1__rows5M", "rep4", "meta.json"), `{"valid":false,"reason":"foreign load"}`)
	// the orchestrator keeps the log of a repetition next to its directory: it is not a repetition
	put(t, filepath.Join(d, "cells", "w1__s1__rows5M", "rep1.log"), "log\n")
	// a proof run marks every repetition invalid with its reason
	put(t, filepath.Join(d, "cells", "w2a__s1__proof", "rep1", "summary.tsv"), "tps\t77777\ttx/s\n")
	put(t, filepath.Join(d, "cells", "w2a__s1__proof", "rep1", "meta.json"), `{"valid":false,"reason":"proof run on a shared machine"}`)
	put(t, filepath.Join(d, "cells", "w5__s1__q", "rep1", "summary.tsv"), "q1_digest\taaa\t-\nq1_ms_median\t5\tms\n")
	put(t, filepath.Join(d, "cells", "w5__s1__q", "rep1", "meta.json"), `{"valid":true}`)
	put(t, filepath.Join(d, "cells", "w5__s4__q", "rep1", "meta.json"), `{"valid":true}`)
	put(t, filepath.Join(d, "cells", "w5__s4__q", "rep1", "summary.tsv"), "q1_digest\tbbb\t-\nq1_ms_median\t7\tms\n")
	put(t, filepath.Join(d, "failover", "s4__defaults__P1", "rep1", "cell.json"),
		`{"image":"abc","system":"s4","fault":"P1","leader_changes":1,"run":{"lost_acked_writes":0,"final_read_complete":true},"m1":{"m1_first_ms":5,"m1_median_ms":35,"m1_max_ms":46,"unrecovered":0}}`)
	var b bytes.Buffer
	if err := writeCampaignReport(d, &b); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{"not a production benchmark", "cpu: test", "| tps | 3/3 | 200 | 100 | 300 | tx/s |", "invalid repetition: rep4: foreign load", "digest mismatch in w5|q", "s4__defaults__P1 | abc | 1 |"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "rep1.log") {
		t.Error("a log file next to the repetitions was taken for a repetition")
	}
	if !strings.Contains(s, "invalid repetition: rep1: proof run on a shared machine") || strings.Contains(s, "77777") {
		t.Error("a proof run repetition was not left out with its reason")
	}
	if strings.Contains(s, "9999") {
		t.Error("an invalid repetition was used")
	}
}

// A repetition with a violated invariant, a failed run and a repetition without meta.json never enter a median; they are listed first (issue 119, review H1).
func TestCampaignReportInvalidRepetitions(t *testing.T) {
	d := t.TempDir()
	c := filepath.Join(d, "cells", "w9__s4__max")
	ok := "tps\t100\ttx/s\ncheck_violations\t0\tfindings\n"
	for _, r := range []string{"rep1", "rep3"} {
		put(t, filepath.Join(c, r, "summary.tsv"), ok)
		put(t, filepath.Join(c, r, "meta.json"), `{"valid":true,"reason":""}`)
	}
	// the run that wrote its summary and then exited 1 on a duplicated transfer: the orchestrator marked it, and a copy without meta.json must not count either
	put(t, filepath.Join(c, "rep2", "summary.tsv"), "tps\t9999\ttx/s\ncheck_violations\t1\tfindings\ncheck_duplicate_refs\t1\trefs\n")
	put(t, filepath.Join(c, "rep2", "meta.json"), `{"valid":true,"reason":""}`) // even a meta that says valid cannot rescue a violating summary
	put(t, filepath.Join(c, "rep2", "check.json"), `{"examples":["duplicate ref 5-3-17 in 2 rows"]}`)
	put(t, filepath.Join(c, "rep4", "summary.tsv"), "tps\t8888\ttx/s\ncheck_violations\t0\tfindings\n") // no meta.json
	put(t, filepath.Join(c, "rep5-failed1", "summary.tsv"), "tps\t7777\ttx/s\ncheck_violations\t0\tfindings\n")
	put(t, filepath.Join(c, "rep5-failed1", "meta.json"), `{"valid":true,"reason":""}`)
	var b bytes.Buffer
	if err := writeCampaignReport(d, &b); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, bad := range []string{"9999", "8888", "7777"} {
		if strings.Contains(s, bad) {
			t.Errorf("an invalid repetition entered a figure (%s):\n%s", bad, s)
		}
	}
	for _, want := range []string{"2 valid repetition(s), 3 invalid", "invariant violation: check_violations = 1; examples: duplicate ref 5-3-17", "rep4: no meta.json", "rep5-failed1: the run of this repetition failed", "Invalid repetitions: failed runs and violations", "| tps | 2/2 | 100 | 100 | 100 | tx/s |"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	if strings.Index(s, "Invalid repetitions: failed runs") > strings.Index(s, "## w9") {
		t.Error("the invalid repetitions are not listed before the cells")
	}
	if strings.Count(s, "not a production benchmark") < 2 {
		t.Error("the label is not under every cell")
	}
}
