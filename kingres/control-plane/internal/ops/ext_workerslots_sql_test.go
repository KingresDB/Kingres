// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"strings"
	"testing"
)

// The query of the next value of max_worker_processes does not read an error text of PostgreSQL (review of 0.5.0, L2): it asks for the pending restart, checks
// that the value is a number in the range of the parameter, and falls back to the running value.
func TestWorkerSlotsSQLReadsNoErrorText(t *testing.T) {
	if strings.Contains(workerSlotsSQL, "could not be applied") || strings.Contains(workerSlotsSQL, "s.error =") {
		t.Fatal("the query matches the text of an error")
	}
	for _, want := range []string{"p.pending_restart", "s.error IS NULL", "min_val", "max_val", "'^[0-9]{1,9}$'", "current_setting('max_worker_processes')"} {
		if !strings.Contains(workerSlotsSQL, want) {
			t.Errorf("the query lacks %q", want)
		}
	}
}
