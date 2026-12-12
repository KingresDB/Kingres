// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// Migration 0060 and RecordsInRules on a real system database: the set holds every reject rule, the revision rises at each change, the rule goes with its
// transfer, and the same rule twice is one row.
func TestRecordsInRules(t *testing.T) {
	conn := sysConn(t)
	ctx := context.Background()
	var a, b int64
	for i, p := range []*int64{&a, &b} {
		if err := conn.QueryRow(ctx, insertTransfer, "in", []string{"shop", "crm"}[i], "preparing").Scan(p); err != nil {
			t.Fatal(err)
		}
	}
	st := livetransfer.RecordsInRules{Records: recordsOn(conn)}
	pa, err := livetransfer.PlanInRules(a, "alice", "kingres_transfer_1_aa")
	if err != nil {
		t.Fatal(err)
	}
	pb, _ := livetransfer.PlanInRules(b, "bob", "kingres_transfer_2_bb")
	s1, err := st.Put(ctx, pa)
	if err != nil || len(s1.Rules) != 1 || !s1.Rules[0].Reject || s1.Rules[0].Role != "alice" {
		t.Fatalf("%+v %v", s1, err)
	}
	if _, err := st.Put(ctx, pa); err != nil {
		t.Fatal(err)
	}
	s2, err := st.Put(ctx, pb)
	if err != nil || len(s2.Rules) != 2 || s2.Revision <= s1.Revision {
		t.Fatalf("%+v %v", s2, err)
	}
	s3, err := st.Delete(ctx, a)
	if err != nil || len(s3.Rules) != 1 || s3.Rules[0].Role != "bob" || s3.Revision <= s2.Revision {
		t.Fatalf("%+v %v", s3, err)
	}
	if s, err := st.Delete(ctx, a); err != nil || len(s.Rules) != 1 {
		t.Fatalf("a second delete: %+v %v", s, err)
	}
	// The rule goes with its transfer.
	if _, err := conn.Exec(ctx, `DELETE FROM kingres_cp.live_transfer WHERE transfer_id = $1`, b); err != nil {
		t.Fatal(err)
	}
	if s, err := st.Delete(ctx, 12345); err != nil || len(s.Rules) != 0 {
		t.Fatalf("%+v %v", s, err)
	}
}
