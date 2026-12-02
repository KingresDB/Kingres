// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"testing"
	"time"
)

func TestScratchPerServerLimitsTheInstancesThatRunAtOnce(t *testing.T) {
	ctx := context.Background()
	r1, err := acquireScratch(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := acquireScratch(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	// a third waits, and a cancelled wait gives up without taking a place
	cctx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	if _, err := acquireScratch(cctx, 2); err == nil {
		t.Fatal("a third scratch instance was admitted beside two")
	}
	got := make(chan func(), 1)
	go func() {
		r, err := acquireScratch(ctx, 2)
		if err != nil {
			t.Error(err)
			return
		}
		got <- r
	}()
	select {
	case <-got:
		t.Fatal("the third did not wait for a place")
	case <-time.After(100 * time.Millisecond):
	}
	r1()
	r1() // giving a place back twice gives back one
	var r3 func()
	select {
	case r3 = <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("the place that was given back was not taken by the one that waited")
	}
	// two run again (r2 and r3): a fourth waits
	cctx2, cancel2 := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel2()
	if _, err := acquireScratch(cctx2, 2); err == nil {
		t.Fatal("a place given back twice made room for two")
	}
	r2()
	r3()
	// one at a time when the setting is zero (the default)
	one, err := acquireScratch(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	cctx3, cancel3 := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel3()
	if _, err := acquireScratch(cctx3, 0); err == nil {
		t.Fatal("two scratch instances ran with the setting at zero")
	}
	one()
}
