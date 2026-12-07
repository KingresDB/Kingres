// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"testing"
	"time"
)

func quickDry(seed uint64) DryRunConfig {
	c := DefaultDryRun(seed)
	c.VirtualMs = 5 * 60 * 1000
	c.Scale = 300 // one real second
	return c
}

func TestDryRunEndToEndPasses(t *testing.T) {
	r, err := DryRun(context.Background(), quickDry(11))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Schedule.Events) == 0 {
		t.Fatal("the schedule has no events")
	}
	if r.Record.Applied == 0 || r.Record.Applied != r.Record.Healed {
		t.Fatalf("applied %d healed %d", r.Record.Applied, r.Record.Healed)
	}
	if r.Ops[OK] < 100 {
		t.Fatalf("only %d acknowledged operations: %v", r.Ops[OK], r.Ops)
	}
	if r.Outages > 0 && r.Ops[Info]+r.Ops[Fail] == 0 {
		t.Fatalf("%d outages left no failed or indeterminate operation", r.Outages)
	}
	if len(r.Check.Violations) != 0 {
		t.Fatalf("a correct store was reported: %+v", r.Check.Violations)
	}
}

func TestDryRunMutantIsCaught(t *testing.T) {
	c := quickDry(11)
	c.Mutant = true
	r, err := DryRun(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Check.Violations) == 0 {
		t.Fatal("a store that serves old values passed the checker")
	}
}

func TestDryRunSameSeedSameSchedule(t *testing.T) {
	a, err := DryRun(context.Background(), quickDry(5))
	if err != nil {
		t.Fatal(err)
	}
	b, err := DryRun(context.Background(), quickDry(5))
	if err != nil {
		t.Fatal(err)
	}
	ja, _ := a.Schedule.JSON()
	jb, _ := b.Schedule.JSON()
	if string(ja) != string(jb) {
		t.Fatal("the same seed gave two schedules")
	}
}

func TestDryRunStopsWhenInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := quickDry(3)
	c.Scale = 30 // ten real seconds, cut short
	go func() {
		<-time.After(300 * time.Millisecond)
		cancel()
	}()
	_, err := DryRun(ctx, c)
	if err == nil {
		t.Fatal("an interrupted run reported success")
	}
}

func TestDryRunRefusals(t *testing.T) {
	for _, c := range []DryRunConfig{{Seed: 1, Scale: 1, Groups: 1}, {Seed: 1, VirtualMs: 1000, Groups: 1}, {Seed: 1, VirtualMs: 1000, Scale: 1}} {
		if _, err := DryRun(context.Background(), c); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
}
