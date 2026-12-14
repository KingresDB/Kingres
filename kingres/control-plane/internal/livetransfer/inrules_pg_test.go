// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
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

// The outgoing allow rules (AccessStore, 0.4.1) and the incoming reject rules (RecordsInRules, phase 24) are one set: whichever direction writes it, it holds the rules of
// the other, in the same order (the allow rules by transfer, then the reject rules by transfer), with the one revision counter. A write of one direction therefore never
// takes the rules of the other out of pg_hba.conf.
func TestTheOutgoingAndTheIncomingRulesAreOneSet(t *testing.T) {
	conn := sysConn(t)
	ctx := context.Background()
	var out, in int64
	if err := conn.QueryRow(ctx, insertTransfer, "out", "shop", livetransfer.StateStreaming).Scan(&out); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, insertTransfer, "in", "crm", "preparing").Scan(&in); err != nil {
		t.Fatal(err)
	}
	access := livetransfer.AccessStore{Records: recordsOn(conn)}
	rejects := livetransfer.RecordsInRules{Records: recordsOn(conn)}
	r1, role1, err := livetransfer.AccessRulesOf(out, "shop", []string{"203.0.113.0/24"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := access.Put(ctx, out, role1, r1); err != nil {
		t.Fatal(err)
	}
	plan, err := livetransfer.PlanInRules(in, "alice", "kingres_transfer_9_aa")
	if err != nil {
		t.Fatal(err)
	}
	fromIn, err := rejects.Put(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	fromOut, err := access.Set(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cur, err := rejects.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]instance.TransferRules{"the incoming write": fromIn, "the outgoing read": fromOut, "the current set": cur} {
		if len(set.Rules) != len(r1)+1 || set.Revision != fromIn.Revision {
			t.Fatalf("%s: %d rules at revision %d, want %d at %d", name, len(set.Rules), set.Revision, len(r1)+1, fromIn.Revision)
		}
		for i, r := range r1 {
			if set.Rules[i] != r {
				t.Errorf("%s: rule %d is %+v, want the allow rule %+v", name, i, set.Rules[i], r)
			}
		}
		if last := set.Rules[len(set.Rules)-1]; !last.Reject || last.Role != "alice" {
			t.Errorf("%s: the last rule is %+v, want the reject rule of alice", name, last)
		}
	}
	// the set renders: the allow rules of the transfer role and the reject lines of the person, in one file
	text, err := instance.RenderHBAFull(nil, false, instance.NodeTrust{}, fromOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "kingres_xfer_") || !strings.Contains(text, "203.0.113.0/24") || !strings.Contains(text, `+"alice"`) || !strings.Contains(text, "reject") {
		t.Errorf("the rendered rules lack one of the two kinds:\n%s", text)
	}
}
