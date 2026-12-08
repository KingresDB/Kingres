// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"strings"
	"testing"
)

// The context printed for a resurrected row names the read, the node that answered it, the retire and the prepared
// transactions of the nodes around it, and leaves out what is outside the window.
func TestExplainStaleNamesTheContext(t *testing.T) {
	const s = int64(1e9)
	ev := []Event{
		{Index: 0, TimeNS: 10 * s, Process: 1, Type: Invoke, F: FRetire, Tx: 7},
		{Index: 1, TimeNS: 11 * s, Process: 1, Type: OK, F: FRetire, Tx: 7},
		{Index: 2, TimeNS: 11*s + 5, Process: -3, Type: SampleEvent, F: "prepared", Via: 2, Note: "1: gid-x"},
		{Index: 3, TimeNS: 11*s + 9, Process: 4, Type: Invoke, F: FRead, Via: 1, Shape: ShapeScan},
		{Index: 4, TimeNS: 2 * s, Process: -3, Type: SampleEvent, F: "prepared", Via: 0, Note: "9: far-away"},
	}
	rep := &Report{Violations: []Anomaly{{Kind: KResurrected, Violation: true, Read: 3, Tx: 7}}}
	var sb strings.Builder
	explainStale(&sb, ev, rep)
	out := sb.String()
	for _, want := range []string{"read 3", "via node 1", "node 2 prepared 1: gid-x", "retire ok of transaction 7"} {
		if !strings.Contains(out, want) {
			t.Errorf("the context lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "far-away") {
		t.Errorf("a sample outside the window is listed:\n%s", out)
	}
	if !classicViolation(rep) || classicViolation(&Report{Violations: []Anomaly{{Kind: KFractured}}}) {
		t.Error("classicViolation must count everything but a fracture")
	}
}
