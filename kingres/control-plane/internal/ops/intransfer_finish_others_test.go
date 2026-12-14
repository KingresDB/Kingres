// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"testing"
)

type finOnlyFanout struct {
	listFanout
	calls []string
	ops   []importRenameOp
}

func (f *finOnlyFanout) Apply(_ context.Context, server, kind string, params any) error {
	f.calls = append(f.calls, server+":"+kind)
	if op, ok := params.(importRenameOp); ok {
		f.ops = append(f.ops, op)
	}
	return nil
}

// The finish of the rename is sent to every other server by a function of its own, so that a run that finds this server finished still sends it (review of 0.5.0, L4).
func TestIncomingFinishOthersSendsTheFinishToEveryServer(t *testing.T) {
	f := &finOnlyFanout{}
	o := &Ops{Fanout: f}
	marker := importMarker("kingres_imp_x")
	if err := o.incomingFinishOthers(context.Background(), []string{"b", "c"}, "app", "kingres_imp_x", marker); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 || f.calls[0] != "b:"+ApplyImportRename || f.calls[1] != "c:"+ApplyImportRename {
		t.Fatalf("calls: %v", f.calls)
	}
	for _, op := range f.ops {
		if !op.Finish || op.From != "app" || op.Marker != marker {
			t.Fatalf("op: %+v", op)
		}
	}
}
