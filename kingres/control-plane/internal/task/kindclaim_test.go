// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import (
	"strings"
	"testing"
)

func TestKindFilterMatches(t *testing.T) {
	ha := []string{"server.failover", "replication.restorePreferredPrimaries"}
	for _, tc := range []struct {
		f    KindFilter
		kind string
		want bool
	}{
		{KindFilter{}, "anything", true},
		{KindFilter{Exclude: true}, "anything", true},
		{KindFilter{Kinds: ha}, "server.failover", true},
		{KindFilter{Kinds: ha}, "standby.reconcile", false},
		{KindFilter{Kinds: ha, Exclude: true}, "server.failover", false},
		{KindFilter{Kinds: ha, Exclude: true}, "replication.restorePreferredPrimaries", false},
		{KindFilter{Kinds: ha, Exclude: true}, "standby.reconcile", true},
	} {
		if got := tc.f.Matches(tc.kind); got != tc.want {
			t.Errorf("%+v matches %q = %v, want %v", tc.f, tc.kind, got, tc.want)
		}
	}
}

// The condition of the claim of the HA loop and of the normal loop is the only thing that changes in claimSQL: the lease, the epoch, the guard lock and
// the order stay those of Claim.
func TestClaimSQLForAKindFilter(t *testing.T) {
	in := kindCond(KindFilter{Kinds: []string{"a"}})
	out := kindCond(KindFilter{Kinds: []string{"a"}, Exclude: true})
	if in != "kind = ANY($3::text[])" || out != "NOT (kind = ANY($3::text[]))" {
		t.Fatalf("the conditions are %q and %q", in, out)
	}
	for _, cond := range []string{in, out} {
		q := strings.Replace(claimSQL, "%s", cond, 1)
		for _, must := range []string{"pg_try_advisory_xact_lock(", "ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED", "lease_epoch = lease_epoch + 1", "lease_expires_at <= clock_timestamp()", cond} {
			if !strings.Contains(q, must) {
				t.Errorf("the claim with %q lacks %q", cond, must)
			}
		}
		if strings.Contains(q, "%s") {
			t.Error("the placeholder is still in the query")
		}
	}
}
