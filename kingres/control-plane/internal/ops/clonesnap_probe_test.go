// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/storageprobe"
)

// A probe that the budget of the plan cuts off still finishes and is kept: the next plan finds the measurement (it used to be forgotten, so a slow disk was never measured).
func TestAProbeThatOutlastsTheBudgetIsKeptForTheNextPlan(t *testing.T) {
	o := &Ops{}
	started := make(chan struct{})
	release := make(chan struct{})
	slow := func(context.Context) storageprobe.Result {
		close(started)
		<-release
		return storageprobe.Result{Share: clonesnap.ShareNo, CopyBytesPerSecond: 123 << 20}
	}
	pctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	got := o.probeWithin(context.Background(), pctx, "dev1", slow)
	<-started
	if got.CopyBytesPerSecond != 0 || got.Share != clonesnap.ShareUnknown {
		t.Fatalf("the plan that ran out of time got a measurement: %+v", got)
	}
	close(release)
	var next storageprobe.Result
	for i := 0; i < 100; i++ {
		next = o.probeWithin(context.Background(), context.Background(), "dev1", func(context.Context) storageprobe.Result {
			t.Error("the probe ran again")
			return storageprobe.Result{}
		})
		if next.CopyBytesPerSecond != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if next.CopyBytesPerSecond != 123<<20 {
		t.Fatalf("the next plan did not find the kept measurement: %+v", next)
	}
}
