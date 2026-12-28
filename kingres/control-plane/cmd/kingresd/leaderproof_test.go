// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/leader"
)

type fakeProofs struct {
	recorded, proven string
	asked            int
}

func (f *fakeProofs) RecordedHolder(int32) string { return f.recorded }
func (f *fakeProofs) ProveHolder(context.Context, int32) string {
	f.asked++
	return f.proven
}

// The server s1 keeps a standby of the map group that still follows s2; the group has moved to s3.
func TestLeaderOfFollowsTheProofOverAnOldCopy(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := time.Unix(1000, 0)
	f := &fakeProofs{recorded: "s3", proven: "s3"}
	p := newLeaderProof(f, "s1", log)
	p.now = func() time.Time { return now }
	d := internalDeps{lastLeader: &leaderMemory{}, proof: p,
		leaders: leader.New(func(context.Context) (string, error) { return "s2", nil }, time.Second, nil)}
	of := leaderOf(d)
	if got := of(); got != "s3" {
		t.Fatalf("leader %q, want the proven one", got)
	}
	// One answer of the members is used for a short time only.
	if got := of(); got != "s3" || f.asked != 1 {
		t.Fatalf("%q, asked %d times", got, f.asked)
	}
	// The proof lapses: the overridden leader of the catalog is not followed again, nobody is.
	now = now.Add(proofTTL)
	f.proven = ""
	if got := of(); got != "" || f.asked != 2 {
		t.Fatalf("a proof that is gone: %q, asked %d times", got, f.asked)
	}
	// So too when the own grant ran out and nothing can be asked.
	f.recorded = ""
	if got := of(); got != "" {
		t.Fatalf("without a running holder: %q", got)
	}
}

func TestLeaderProofForgetsTheOverriddenLeader(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	lapsed := func() (*leaderProof, *fakeProofs) {
		f := &fakeProofs{recorded: "s3", proven: "s3"}
		p := newLeaderProof(f, "s1", log)
		if got := p.over(ctx, "s2"); got != "s3" {
			t.Fatalf("the proof: %q", got)
		}
		f.recorded, f.proven = "", ""
		return p, f
	}
	// The catalog names another server: it is followed again, and stays so.
	p, _ := lapsed()
	for _, c := range []string{"", "s3", "s2"} {
		want := c
		if got := p.over(ctx, c); got != want {
			t.Fatalf("catalog %q after the lapse: %q", c, got)
		}
	}
	// The own grantor names the overridden leader as the holder again: the group went back to it.
	p, f := lapsed()
	if got := p.over(ctx, "s2"); got != "" {
		t.Fatalf("lapsed: %q", got)
	}
	f.recorded = "s2"
	if got := p.over(ctx, "s2"); got != "s2" || f.asked != 1 {
		t.Fatalf("held again: %q (asked %d)", got, f.asked)
	}
}

// slowProofs answers when released.
type slowProofs struct {
	release chan struct{}
	asked   atomic.Int32
}

func (s *slowProofs) RecordedHolder(int32) string { return "s3" }
func (s *slowProofs) ProveHolder(ctx context.Context, _ int32) string {
	s.asked.Add(1)
	if d, ok := ctx.Deadline(); !ok || time.Until(d) >= 2*time.Second {
		return "unbounded"
	}
	<-s.release
	return "s3"
}

func TestOneQuestionForTheCallersThatWaitAndNoLockWhileItRuns(t *testing.T) {
	s := &slowProofs{release: make(chan struct{})}
	p := newLeaderProof(s, "s1", slog.New(slog.NewTextHandler(io.Discard, nil)))
	got := make(chan string, 5)
	for range 5 {
		go func() { got <- p.over(context.Background(), "s2") }()
	}
	for s.asked.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	// A caller whose catalog needs no proof is not held up, and the lock is free.
	if !p.mu.TryLock() {
		time.Sleep(20 * time.Millisecond)
		if !p.mu.TryLock() {
			t.Fatal("the lock is held while the members are asked")
		}
	}
	p.mu.Unlock()
	close(s.release)
	for range 5 {
		if g := <-got; g != "s3" {
			t.Fatalf("%q", g)
		}
	}
	if n := s.asked.Load(); n != 1 {
		t.Fatalf("asked %d times", n)
	}
}

func TestLeaderProofRefusals(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	for _, c := range []struct {
		name, catalog, recorded, proven, want string
		asked                                 int
	}{
		{"no record of a running holder: the word of a caller is nothing", "s2", "", "s3", "s2", 0},
		{"the catalog and the grantor agree: nothing is asked", "s2", "s2", "s3", "s2", 0},
		{"this server is the recorded holder", "s2", "s1", "s1", "s2", 0},
		{"the members do not prove the recorded holder", "s2", "s3", "", "s2", 1},
		{"the catalog cannot be read and nothing is proven", "", "s3", "", "", 1},
		{"the catalog cannot be read and the holder is proven", "", "s3", "s3", "s3", 1},
	} {
		f := &fakeProofs{recorded: c.recorded, proven: c.proven}
		if got := newLeaderProof(f, "s1", log).over(ctx, c.catalog); got != c.want || f.asked != c.asked {
			t.Errorf("%s: %q (asked %d), want %q (%d)", c.name, got, f.asked, c.want, c.asked)
		}
	}
	var none *leaderProof
	if got := none.over(ctx, "s2"); got != "s2" {
		t.Errorf("without the lease manager: %q", got)
	}
}
