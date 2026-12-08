// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
)

// The name of a snapshot is the prefix, the id and the nonce, and it is a private name with its own marker, so that the walks over the databases skip it and the drop
// finds it by marker (rule 4).
func TestSnapshotPrivateName(t *testing.T) {
	n := snapshotName(42, "0123456789ab")
	if n != "kingres_snap_42_0123456789ab" || !importdb.HasPrefix(n) || importdb.Marker(n) != "kingres-snap:42_0123456789ab" || len(n) > 63 {
		t.Errorf("the name or its marker: %q %q", n, importdb.Marker(n))
	}
	if !importdb.IsPrivate(n, importdb.Marker(n), true) || importdb.IsPrivate(n, importdb.Marker(n), false) || importdb.IsPrivate(n, importdb.Marker("kingres_clone_42_0123456789ab"), true) {
		t.Error("a snapshot is private only with its own marker and the service role as the owner")
	}
	if err := privateCopyName(n); err != nil {
		t.Errorf("the name of a snapshot is accepted by the steps of the copy: %v", err)
	}
	in := snapshotInput{closureInput: closureInput{Nonce: "0123456789ab"}, Snapshot: 42}
	if in.physical() != n {
		t.Errorf("physical: %q", in.physical())
	}
	if _, ok := in.choice("a", 3); ok {
		t.Error("a choice for an instance that is not in the plan")
	}
}

// Nothing expires unless an administrator says so: no days in the request and none in the setting is no date; the request overrides the setting, and 0 in the request is
// never even when the setting has days.
func TestSnapshotExpiry(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	days := func(d int) *int { return &d }
	s := clonesnap.Default()
	if got := snapshotExpiry(clonesnap.SnapshotRequest{}, s, now); got != nil {
		t.Errorf("the default is never: %v", got)
	}
	if got := snapshotExpiry(clonesnap.SnapshotRequest{ExpireAfterDays: days(0)}, s, now); got != nil {
		t.Errorf("0 days: %v", got)
	}
	if got := snapshotExpiry(clonesnap.SnapshotRequest{ExpireAfterDays: days(30)}, s, now); got == nil || !got.Equal(now.Add(30*24*time.Hour)) {
		t.Errorf("30 days: %v", got)
	}
	s.DatabaseSnapshots.ExpireAfterDays = 7
	if got := snapshotExpiry(clonesnap.SnapshotRequest{}, s, now); got == nil || !got.Equal(now.Add(7*24*time.Hour)) {
		t.Errorf("the setting: %v", got)
	}
	if got := snapshotExpiry(clonesnap.SnapshotRequest{ExpireAfterDays: days(0)}, s, now); got != nil {
		t.Errorf("0 in the request is never, whatever the setting says: %v", got)
	}
}

func TestSnapshotSizesDocument(t *testing.T) {
	m := sizesOf([]byte(`{"1":{"instance":11,"server":"a","source":100,"bytes":99},"2":{"instance":12,"server":"b","source":5,"bytes":5},"x":{"bytes":1},"":{}}`))
	if len(m) != 2 || m[1].Instance != 11 || m[1].Bytes != 99 || m[2].Server != "b" {
		t.Errorf("the sizes: %+v", m)
	}
	if len(sizesOf([]byte(`not json`))) != 0 || len(sizesOf(nil)) != 0 {
		t.Error("a document that is not one has no sizes")
	}
}
