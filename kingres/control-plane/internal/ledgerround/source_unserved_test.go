// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerround

import (
	"context"
	"errors"
	"testing"
)

// A group of the catalogue that has no active primary is a group of the database: it is listed, its read fails, and so the digest cannot say complete.
func TestAGroupWithNoActivePrimaryIsListedAndItsReadFails(t *testing.T) {
	got := withUnservedGroups([]Group{{ID: 0, Server: "n1"}}, []int32{0, 1, 2})
	if len(got) != 3 || got[0].Server != "n1" || got[1] != (Group{ID: 1}) || got[2] != (Group{ID: 2}) {
		t.Fatalf("%+v", got)
	}
	_, err := (&ClusterSource{}).Read(context.Background(), got[1], ReadRequest{})
	var re *ReadError
	if !errors.As(err, &re) || re.Group != 1 || !re.Transport {
		t.Fatalf("%v", err)
	}
	res := Result{Groups: []GroupResult{{Group: got[0], Resp: ReadResponse{}}, {Group: got[1], Err: re}}}
	if u := res.Uncovered(); len(u) != 1 || u[0] != 1 {
		t.Fatalf("uncovered %v", u)
	}
}
