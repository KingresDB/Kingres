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
