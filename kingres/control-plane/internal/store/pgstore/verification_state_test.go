// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestVerificationStateOfTheLastRun(t *testing.T) {
	id := int64(7)
	other := int64(8)
	cases := []struct {
		name       string
		state      string
		last       *int64
		failed, un []int64
		want       string
	}{
		{"clean", "clean", &id, nil, nil, "passed"},
		{"clean, no link known", "clean", nil, nil, nil, "passed"},
		{"extension says problems", "problems", &id, nil, nil, "failed"},
		{"clean but the digest check failed", "clean", &id, []int64{7}, nil, "failed"},
		{"another run failed its digest", "clean", &id, []int64{8}, nil, "passed"},
		{"clean but its task is not finished", "clean", &id, nil, []int64{7}, "running"},
		{"another run is unfinished", "clean", &id, nil, []int64{8}, "passed"},
		{"unfinished beats failed", "clean", &other, []int64{8}, []int64{8}, "running"},
	}
	for _, c := range cases {
		if got := verificationStateOf(c.state, c.last, c.failed, c.un); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestMinVerifiedHeight(t *testing.T) {
	h := func(v int64) *int64 { return &v }
	if minVerifiedHeight(nil) != nil {
		t.Error("no chain: want nil")
	}
	if got := minVerifiedHeight([]api.LedgerChainStatus{{LastVerifiedBlockHeight: h(0)}}); got == nil || *got != 0 {
		t.Errorf("one chain at 0: %v", got)
	}
	if got := minVerifiedHeight([]api.LedgerChainStatus{{LastVerifiedBlockHeight: h(9)}, {LastVerifiedBlockHeight: h(4)}}); got == nil || *got != 4 {
		t.Errorf("minimum over chains: %v", got)
	}
	if got := minVerifiedHeight([]api.LedgerChainStatus{{LastVerifiedBlockHeight: h(9)}, {}}); got != nil {
		t.Errorf("a chain never verified: %v", got)
	}
}

// A status that says passed with a verified height gives the same summary on the database (issue 106).
func TestApplyLedgerStatusPassed(t *testing.T) {
	h, passed := int64(7), "passed"
	st := api.LedgerStatus{VerificationState: &passed, Complete: false, UncoveredShardGroupIDs: []int32{1, 2},
		Chains: []api.LedgerChainStatus{{ShardGroupID: 0, LastVerifiedBlockHeight: &h, VerificationState: &passed}}}
	var db api.Database
	applyLedgerStatus(&db, st)
	s := db.LedgerSummary
	if s.VerificationState == nil || *s.VerificationState != "passed" || s.LastVerifiedBlockHeight == nil || *s.LastVerifiedBlockHeight != 7 ||
		s.Complete == nil || *s.Complete || len(s.UncoveredShardGroupIDs) != 2 || s.UncoveredShardGroupIDs[1] != 2 {
		t.Fatalf("summary = %+v", s)
	}
}
