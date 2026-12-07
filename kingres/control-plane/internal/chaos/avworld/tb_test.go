// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"strings"
	"testing"
)

func TestTBFailureBecomesAnError(t *testing.T) {
	x := newTB("t", nil)
	err := guard(func() { x.Helper(); x.Fatalf("cannot start %d", 3) })
	if err == nil || !strings.Contains(err.Error(), "cannot start 3") || !x.Failed() {
		t.Fatalf("%v", err)
	}
	if err := guard(func() { x.Skip("no cluster") }); err == nil {
		t.Fatal("a skip is an error here: a chaos run never skips quietly")
	}
}

func TestTBCleanupsRunLastFirstOnce(t *testing.T) {
	x := newTB("t", nil)
	var order []int
	x.Cleanup(func() { order = append(order, 1) })
	x.Cleanup(func() { order = append(order, 2) })
	x.Cleanup(func() { panic("a cleanup that fails does not stop the others") })
	x.runCleanups()
	x.runCleanups()
	if len(order) != 2 || order[0] != 2 || order[1] != 1 {
		t.Fatalf("%v", order)
	}
}

// *tb is a testing.TB, so the cluster code accepts it.
var _ testing.TB = (*tb)(nil)
