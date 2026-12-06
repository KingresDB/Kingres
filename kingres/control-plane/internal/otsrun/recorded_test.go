// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package otsrun

import (
	"os"
	"path/filepath"
	"testing"
)

// recordedRuns are the recorded runs against the public calendars that are committed (phase 18, task 2). A run is
// never edited after its commit except by its own `upgrade`, whose events are appended.
var recordedRuns = []string{"ots-run-2026-12-06"}

// TestRecordedRunStillVerifies verifies the committed evidence of every recorded run offline, with the product's
// code, against the table of the repository and the headers the run itself cross-checked: so the evidence cannot
// rot unnoticed. Nothing is fetched.
func TestRecordedRunStillVerifies(t *testing.T) {
	table, err := ParseTable(realTable(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range recordedRuns {
		dir := filepath.Join("..", "..", "..", "docs", "evidence", name)
		if _, err := os.Stat(dir); err != nil {
			t.Skipf("the evidence directory is not here: %v", err)
		}
		all := table
		if b, err := os.ReadFile(filepath.Join(dir, "headers.txt")); err == nil {
			own, err := ParseTable(string(b))
			if err != nil {
				t.Fatalf("%s: headers.txt: %v", name, err)
			}
			all = append(append([]Header(nil), table...), own...)
		}
		rs, err := Verify(dir, all)
		if err != nil || len(rs) == 0 {
			t.Fatalf("%s: %v", name, err)
		}
		for _, r := range rs {
			if r.Status != "verified" {
				t.Errorf("%s %s: status %q, want verified: %v", name, r.ID, r.Status, r.Lines)
			}
		}
	}
}
