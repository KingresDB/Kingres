// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A standby copies the record of the transfer rules with the text of pg_hba.conf, so that a standby that is promoted writes the rules of the transfers again, and a
// rule that was removed on the primary is removed on the standby too.
func TestStandbyFollowsTheRecordOfTheTransferRules(t *testing.T) {
	m := buildRig(t, BuildOptions{}, 1, 101)
	ctx := context.Background()
	tr := TransferRules{Revision: 2, Rules: []TransferRule{{Database: "shop", Role: "kingres_xfer_7", Address: "203.0.113.0/24"}, {Role: "kingres_xfer_7", Kind: TransferRejectOther}}}
	if err := m.SetTransfer(1, tr); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SyncAccess(ctx, 1, 101, "kingres"); err != nil {
		t.Fatal(err)
	}
	dir, _ := m.Dir(101)
	if got, err := m.Transfer(101); err != nil || len(got.Rules) != 2 || got.Revision != 2 {
		t.Fatalf("the standby's record: %+v %v", got, err)
	}
	if changed, err := m.SyncAccess(ctx, 1, 101, "kingres"); err != nil || changed {
		t.Fatalf("a second round changed the standby: %v %v", changed, err)
	}
	if err := m.SetTransfer(1, TransferRules{}); err != nil {
		t.Fatal(err)
	}
	if changed, err := m.SyncAccess(ctx, 1, 101, "kingres"); err != nil || !changed {
		t.Fatalf("the removal was not followed: %v %v", changed, err)
	}
	if _, err := os.Stat(filepath.Join(dir, TransferFile)); !os.IsNotExist(err) {
		t.Fatalf("the record is still on the standby: %v", err)
	}
}
