// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor

import (
	"testing"
	"time"
)

// An alert of a kind that the table of titles does not list gets the kind written as a sentence, not the raw kind (C14).
func TestAlertTitleIsNeverTheRawKind(t *testing.T) {
	for kind, want := range map[string]string{
		"secretKeyLocationWarning": "The key of the secrets lies beside the files that a backup carries",
		"archiveStuck":             "Archive stuck",
		"ledgerNotaryStalled":      "Ledger notary stalled",
		"warmupFailing":            "Warmup failing",
	} {
		if got := titleOf(kind); got != want {
			t.Errorf("titleOf(%q) = %q, want %q", kind, got, want)
		}
	}
	a := makeAlert(1, "restoreRunning", "info", "cluster", "m", time.Time{}, nil, nil, nil)
	if a.Title == "restoreRunning" {
		t.Error("the title of the alert is its raw kind")
	}
}
