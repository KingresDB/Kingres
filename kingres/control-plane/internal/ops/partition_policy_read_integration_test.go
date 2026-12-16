// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The reads of the partitioning policy answer for a table that is not partitioned as for a table without a policy: 404 for the policy and for a run, the
// empty list for the runs (the contract declares no 409 for them). Only the writes call such a table a conflict.
func TestIntegrationPartitionPolicyReadsOfAPlainTable(t *testing.T) {
	o, c, _, _ := policyOps(t)
	ctx := context.Background()
	if err := o.ensureExtensions(ctx, "postgres", []string{ExtTimepart}, false); err != nil {
		t.Fatal(err)
	}
	execAll(t, c, `CREATE TABLE public.plain (ts timestamptz NOT NULL, n int)`)

	statusOf := func(err error) int {
		var p *problem.Problem
		if errors.As(err, &p) {
			return p.Status
		}
		return 0
	}
	if _, err := o.GetPartitionPolicy(ctx, "postgres", "public", "plain"); statusOf(err) != http.StatusNotFound {
		t.Errorf("GetPartitionPolicy of a plain table: %v, want 404", err)
	}
	page, err := o.ListPartitionPolicyRuns(ctx, "postgres", "public", "plain", "", 10, "")
	if err != nil || len(page.Items) != 0 || page.NextCursor != nil {
		t.Errorf("ListPartitionPolicyRuns of a plain table: %+v, %v, want the empty list", page, err)
	}
	if _, err := o.GetPartitionPolicyRun(ctx, "postgres", "public", "plain", 1); statusOf(err) != http.StatusNotFound {
		t.Errorf("GetPartitionPolicyRun of a plain table: %v, want 404", err)
	}
	if _, err := o.PutPartitionPolicy(ctx, "admin", "postgres", "public", "plain", api.PartitionPolicyRequest{PartitionEvery: "P1D", CreateAhead: "P3D", RetentionAction: "drop"}); statusOf(err) != http.StatusConflict {
		t.Errorf("PutPartitionPolicy of a plain table: %v, want 409", err)
	}
}
