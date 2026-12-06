// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"reflect"
	"testing"
)

// The input of a clone names every server, the leader too; the check of the servers at the last step compares with the other servers only.
func TestTheServersOfACloneAreCheckedWithoutThisServer(t *testing.T) {
	o := &Ops{ServerHost: "127.0.0.2"}
	got := o.serversButThis([]string{"127.0.0.2", "127.0.0.3", "127.0.0.4"})
	if want := []string{"127.0.0.3", "127.0.0.4"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if d := serverSetDifference(got, []string{"127.0.0.3", "127.0.0.4"}); len(d) != 0 {
		t.Fatalf("the unchanged cluster differs from itself: %v", d)
	}
	if got := o.serversButThis(nil); len(got) != 0 {
		t.Fatalf("no servers gave %v", got)
	}
}

// The identifier of a distributed transaction has three forms (contrib/kingres_shard/src/recovery.c); the quiet step must know all of them as the extension's, or a clone
// under a distributed write load ends with "a prepared transaction that is not one of the extension's" (found by the first cluster run of TestCloneAtomicCutUnderLoad).
func TestTheThreeFormsOfADistributedTransactionNameAreTheExtensions(t *testing.T) {
	for _, gid := range []string{"kingres_h1_1_1015978_878_1_9abab956f5a70eda", "kingres_g2_1_4242_77_3", "kingres_3_4242_77_1", "kingres_3_4242_77_1_2"} {
		if !ownGIDRE.MatchString(gid) {
			t.Errorf("%q is a name of the extension and is not recognised", gid)
		}
	}
	for _, gid := range []string{"mine", "kingres_", "kingresx_1_2", "xkingres_1_2", "kingres_hx_1_2", "kingres_h_1"} {
		if ownGIDRE.MatchString(gid) {
			t.Errorf("%q is not a name of the extension and is recognised", gid)
		}
	}
}
