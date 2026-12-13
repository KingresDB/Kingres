// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// C19: the server that made the cluster wrote the stored rules in its own process and has no recorded revision: it holds the stored revision like the other
// servers, not the 0 of its memory (the page of the network access listed it as "Pending" at revision 0 beside the others at 1).
func TestTheStatusOfTheServerThatMadeTheClusterIsTheStoredRevision(t *testing.T) {
	o := &Ops{ServerHost: "s1", Fanout: &listFan{others: []OtherServer{{ID: "s2"}, {ID: "s3"}}}}
	got := o.applyStatusOfAll(context.Background(), api.NetworkApplyStatus{ServerID: "s1", AppliedRevision: 0}, 1)
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	for _, s := range got {
		if s.AppliedRevision != 1 {
			t.Errorf("%s is at revision %d, want 1", s.ServerID, s.AppliedRevision)
		}
	}
	// a server whose apply failed keeps its error and its revision
	msg := "the rules could not be applied"
	got = o.applyStatusOfAll(context.Background(), api.NetworkApplyStatus{ServerID: "s1", AppliedRevision: 0, Error: &msg}, 2)
	if got[0].AppliedRevision != 0 || got[0].Error == nil {
		t.Errorf("a failed apply is hidden: %+v", got[0])
	}
}
