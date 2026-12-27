// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

func TestTargetVerdict(t *testing.T) {
	moved := []ops.MovedPrimary{{Group: 1, Old: "a:5432", New: "b:5432"}}
	e := targetVerdict(moved, false, false)
	if e == nil {
		t.Fatal("a moved primary does not stop the transfer")
	}
	got := codeOf(fmt.Errorf("apply: %w", e))
	for _, want := range []string{"target_primary_moved: shard group 1", "on a:5432", "now on b:5432", "Nothing was lost on the source", "Switch the group back", "abandon the transfer"} {
		if !strings.Contains(got, want) {
			t.Errorf("the detail %q lacks %q", got, want)
		}
	}
	if !isTargetDetail(got) || isTargetDetail("stream_interrupted") {
		t.Error("isTargetDetail")
	}
	// a failover that is not over stops the cut-over and the finish, not the copy and the stream
	if targetVerdict(nil, true, false) != nil || targetVerdict(nil, false, true) != nil {
		t.Error("stopped without a reason")
	}
	if e := targetVerdict(nil, true, true); e == nil || !strings.HasPrefix(codeOf(e), "target_failover_running:") {
		t.Errorf("a running failover: %v", e)
	}
}
