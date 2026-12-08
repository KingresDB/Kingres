// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import "testing"

var testIdent = Identity{ID: 7, NameHex: "a1b2c3d4", ClusterID: "c-9f3.example"}

func TestNamesFollowTheDesign(t *testing.T) {
	cases := []struct {
		got  func() (string, error)
		want string
	}{
		{func() (string, error) { return PublicationName(7) }, "kingres_xfer_7"},
		{func() (string, error) { return RoleName(7) }, "kingres_xfer_7"},
		{func() (string, error) { return SlotName(7, 2) }, "kingres_xfer_7_g2"},
		{func() (string, error) { return CutName(7) }, "kingres_xfer_7_cut"},
		{func() (string, error) { return SubscriptionName(testIdent, 0) }, "kingres_xfer_7_a1b2c3d4_g0"},
		{func() (string, error) { return Marker(testIdent) }, "kingres-transfer:c-9f3.example:7:a1b2c3d4"},
	}
	for _, c := range cases {
		got, err := c.got()
		if err != nil || got != c.want {
			t.Errorf("got %q, %v; want %q", got, err, c.want)
		}
	}
}

func TestNamesRefuseBadParts(t *testing.T) {
	if _, err := PublicationName(0); err == nil {
		t.Error("id 0 accepted")
	}
	if _, err := SlotName(1, -1); err == nil {
		t.Error("negative group accepted")
	}
	for _, bad := range []Identity{
		{ID: 1, NameHex: "A1B2C3D4", ClusterID: "c"},
		{ID: 1, NameHex: "a1b2c3", ClusterID: "c"},
		{ID: 1, NameHex: "a1b2c3d4", ClusterID: "c:1"},
		{ID: 1, NameHex: "a1b2c3d4", ClusterID: ""},
		{ID: 1, NameHex: "a1b2c3d4", ClusterID: "c'; drop"},
		{ID: 0, NameHex: "a1b2c3d4", ClusterID: "c"},
	} {
		if _, err := SubscriptionName(bad, 0); err == nil {
			t.Errorf("%+v accepted", bad)
		}
		if _, err := Marker(bad); err == nil {
			t.Errorf("marker of %+v accepted", bad)
		}
	}
}

func TestSubscriptionNameFitsAnIdentifier(t *testing.T) {
	n, err := SubscriptionName(Identity{ID: 999999999999999999, NameHex: "ffffffff", ClusterID: "c"}, 1<<20)
	if err != nil || len(n) > 63 {
		t.Fatalf("%q (%d bytes), %v", n, len(n), err)
	}
}

func TestMarkerRoundTripAndOwnership(t *testing.T) {
	m, _ := Marker(testIdent)
	got, ok := ParseMarker(m)
	if !ok || got != testIdent {
		t.Fatalf("round trip: %+v %v", got, ok)
	}
	if !testIdent.OwnsMarker(m) {
		t.Error("own marker not recognised")
	}
	// the same id and random part under another cluster, or another record of this cluster, is not ours
	for _, other := range []Identity{
		{ID: 7, NameHex: "a1b2c3d4", ClusterID: "other"},
		{ID: 8, NameHex: "a1b2c3d4", ClusterID: "c-9f3.example"},
		{ID: 7, NameHex: "00000000", ClusterID: "c-9f3.example"},
	} {
		om, _ := Marker(other)
		if testIdent.OwnsMarker(om) {
			t.Errorf("marker of %+v taken as ours", other)
		}
	}
	for _, junk := range []string{"", "kingres-transfer:", "kingres-transfer:c:0:a1b2c3d4", "kingres-transfer:c:1:a1b2c3d4 ", "x kingres-transfer:c:1:a1b2c3d4", "kingres-transfer:c:1:a1b2c3d4\n"} {
		if _, ok := ParseMarker(junk); ok {
			t.Errorf("%q parsed", junk)
		}
	}
}

func TestTablesyncSlots(t *testing.T) {
	oids := []uint32{16400}
	if !IsTablesyncSlot("pg_16400_sync_16385_7312345678901234567", oids) {
		t.Error("recorded slot not recognised")
	}
	// 164000 shares the digits of 16400 but is another subscription
	if IsTablesyncSlot("pg_164000_sync_16385_7312345678901234567", oids) {
		t.Error("prefix of another oid matched")
	}
	if !IsUntrackedTablesyncSlot("pg_164000_sync_16385_7312345678901234567", oids) {
		t.Error("untracked slot not listed")
	}
	if IsTablesyncSlot("kingres_xfer_7_g0", oids) || IsUntrackedTablesyncSlot("kingres_xfer_7_g0", oids) {
		t.Error("main slot taken for a tablesync slot")
	}
	if IsTablesyncSlot("pg_16400_sync_x_1", oids) {
		t.Error("malformed slot matched")
	}
}

func TestGroupOfSlotNameReadsWhatSlotNameWrites(t *testing.T) {
	for _, g := range []int{0, 1, 17} {
		n, err := SlotName(42, g)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := GroupOfSlotName(n); !ok || got != g {
			t.Errorf("%s: %d %v", n, got, ok)
		}
	}
	for _, bad := range []string{"", "ks_move_3", "kingres_xfer_1", "kingres_xfer_1_g", "pg_1_sync_2_3", "kingres_xfer_1_g2_x"} {
		if _, ok := GroupOfSlotName(bad); ok {
			t.Errorf("%q must not parse", bad)
		}
	}
}

// The states of the tables are read for the subscriptions of this transfer only and each carries the group of its subscription (review M2).
func TestTableStateOfReadsTheGroupAndOnlyOfThisTransfer(t *testing.T) {
	id := Identity{ID: 7, NameHex: "a1b2c3d4", ClusterID: "c-9f3.example"}
	cases := []struct {
		sub   string
		group int
		ok    bool
	}{
		{"kingres_xfer_7_a1b2c3d4_g0", 0, true},
		{"kingres_xfer_7_a1b2c3d4_g12", 12, true},
		{"kingres_xfer_7_a1b2c3d4_g", 0, false},
		{"kingres_xfer_7_a1b2c3d4_g01", 0, false},
		{"kingres_xfer_7_a1b2c3d4_g-1", 0, false},
		{"kingres_xfer_71_a1b2c3d4_g0", 0, false},
		{"kingres_xfer_7_ffffffff_g0", 0, false}, // another cluster's transfer with the same id
		{"my_own_subscription", 0, false},
	}
	for _, c := range cases {
		ts, ok := TableStateOf(id, "public", "t", "r", c.sub)
		if ok != c.ok || (ok && (ts.Group != c.group || ts.State != 'r' || ts.Schema != "public" || ts.Name != "t")) {
			t.Errorf("%s: %+v %v", c.sub, ts, ok)
		}
	}
	if _, ok := TableStateOf(id, "public", "t", "", "kingres_xfer_7_a1b2c3d4_g0"); ok {
		t.Error("a row without a state was taken")
	}
	p, err := SubscriptionPrefix(id)
	if err != nil || p != "kingres_xfer_7_a1b2c3d4_g" {
		t.Errorf("%q %v", p, err)
	}
}
