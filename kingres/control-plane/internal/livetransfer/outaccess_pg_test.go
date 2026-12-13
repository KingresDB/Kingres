// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer_test

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// The rows of the access rules: the set is the rows of the transfers that are not over, in the order of the transfers; the row of a transfer that ended (any way) is
// removed by the next reading; Put replaces, Delete is idempotent, and the revision moves with every change of the set.
func TestAccessStoreSetFollowsTheTransfersThatAreNotOver(t *testing.T) {
	conn := sysConn(t)
	ctx := context.Background()
	a := livetransfer.AccessStore{Records: recordsOn(conn)}
	var one, two int64
	if err := conn.QueryRow(ctx, insertTransfer, "out", "shop", livetransfer.StateCopying).Scan(&one); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, insertTransfer, "out", "crm", livetransfer.StateStreaming).Scan(&two); err != nil {
		t.Fatal(err)
	}
	set, err := a.Set(ctx)
	if err != nil || len(set.Rules) != 0 {
		t.Fatalf("empty: %+v %v", set, err)
	}
	r1, role1, err := livetransfer.AccessRulesOf(one, "shop", []string{"203.0.113.0/24"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, role2, _ := livetransfer.AccessRulesOf(two, "crm", nil, nil)
	if err := a.Put(ctx, two, role2, r2); err != nil {
		t.Fatal(err)
	}
	if err := a.Put(ctx, one, role1, r1); err != nil {
		t.Fatal(err)
	}
	set, err = a.Set(ctx)
	if err != nil || len(set.Rules) != len(r1)+len(r2) || set.Rules[0].Role != role1 || set.Rules[len(set.Rules)-1].Role != role2 {
		t.Fatalf("both: %+v %v", set, err)
	}
	rev := set.Revision
	// Put again replaces the row, it does not add to it.
	if err := a.Put(ctx, one, role1, r1); err != nil {
		t.Fatal(err)
	}
	if again, _ := a.Set(ctx); len(again.Rules) != len(set.Rules) || again.Revision <= rev {
		t.Errorf("a second put: %d rules, revision %d after %d", len(again.Rules), again.Revision, rev)
	}
	// A transfer that ended any way has no rule in the next reading, whether or not a step removed its row.
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.live_transfer SET state = 'expired' WHERE transfer_id = $1`, one); err != nil {
		t.Fatal(err)
	}
	set, err = a.Set(ctx)
	if err != nil || len(set.Rules) != len(r2) || set.Rules[0].Role != role2 {
		t.Fatalf("after the expiry: %+v %v", set, err)
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.live_transfer_access WHERE transfer_id = $1`, one).Scan(&n); err != nil || n != 0 {
		t.Errorf("the row of the expired transfer is left: %d %v", n, err)
	}
	for i := 0; i < 2; i++ { // idempotent
		if err := a.Delete(ctx, two); err != nil {
			t.Fatal(err)
		}
	}
	if set, err = a.Set(ctx); err != nil || len(set.Rules) != 0 {
		t.Fatalf("after the delete: %+v %v", set, err)
	}
	if err := set.Validate(); err != nil {
		t.Fatal(err)
	}
}
