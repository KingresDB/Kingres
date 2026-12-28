// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"io"
	"log/slog"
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
	now = now.Add(proofTTL)
	f.proven = ""
	if got := of(); got != "s2" || f.asked != 2 {
		t.Fatalf("a proof that is gone: %q, asked %d times", got, f.asked)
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
