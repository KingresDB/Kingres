// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc_test

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// CheckRoutingRecord is the contract of the record of the routing settings that every repository keeps: the first writer wins, a second record changes nothing, and the clear
// empties it. The memory repository runs it here and the PostgreSQL one in the test of migration 0071.
func CheckRoutingRecord(t *testing.T, r upgradesvc.Repo) {
	t.Helper()
	ctx := context.Background()
	if got, err := r.RoutingRecord(ctx); err != nil || len(got) != 0 {
		t.Fatalf("a record at the start: %v %v", got, err)
	}
	if ok, err := r.RecordRouting(ctx, nil); err != nil || ok {
		t.Errorf("an empty record: %v %v", ok, err)
	}
	first := map[string]string{"enable_pushdown_a": "on", "enable_pushdown_b": "off"}
	if ok, err := r.RecordRouting(ctx, first); err != nil || !ok {
		t.Fatalf("the first record: %v %v", ok, err)
	}
	// a name that has a record keeps it (the second writer would otherwise record the off that the first one set); a name that has none is recorded beside the others
	if ok, err := r.RecordRouting(ctx, map[string]string{"enable_pushdown_a": "off"}); err != nil || ok {
		t.Errorf("a name that is recorded was recorded again: %v %v", ok, err)
	}
	if ok, err := r.RecordRouting(ctx, map[string]string{"enable_pushdown_a": "off", "other": "x"}); err != nil || !ok {
		t.Errorf("the new name: %v %v", ok, err)
	}
	got, err := r.RoutingRecord(ctx)
	if err != nil || len(got) != 3 || got["enable_pushdown_a"] != "on" || got["enable_pushdown_b"] != "off" || got["other"] != "x" {
		t.Errorf("the record is %v %v", got, err)
	}
	got["enable_pushdown_a"] = "changed" // a copy: the repository is not changed by the caller
	if again, _ := r.RoutingRecord(ctx); again["enable_pushdown_a"] != "on" {
		t.Error("the record was changed through the returned map")
	}
	if err := r.ClearRoutingRecord(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.ClearRoutingRecord(ctx); err != nil {
		t.Errorf("clearing twice: %v", err)
	}
	if got, _ := r.RoutingRecord(ctx); len(got) != 0 {
		t.Errorf("after the clear: %v", got)
	}
	if ok, _ := r.RecordRouting(ctx, first); !ok {
		t.Error("a record after the clear")
	}
}

func TestTheMemoryRepositoryKeepsTheRoutingRecord(t *testing.T) {
	CheckRoutingRecord(t, upgradesvc.NewMemRepo())
}

// CheckStartAudited is the contract of the record of the start: true the first time for a run and false after, whoever asks, and true again for the next run.
func CheckStartAudited(t *testing.T, r upgradesvc.Repo) {
	t.Helper()
	ctx := context.Background()
	for i, want := range []bool{true, false, false} {
		if got, err := r.MarkStartAudited(ctx, 41); err != nil || got != want {
			t.Errorf("run 41, call %d: %v %v, want %v", i, got, err, want)
		}
	}
	if got, err := r.MarkStartAudited(ctx, 42); err != nil || !got {
		t.Errorf("run 42: %v %v", got, err)
	}
	if got, _ := r.MarkStartAudited(ctx, 42); got {
		t.Error("run 42 twice")
	}
}

func TestTheMemoryRepositoryKeepsTheStartAudited(t *testing.T) {
	CheckStartAudited(t, upgradesvc.NewMemRepo())
}
