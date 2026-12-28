// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// A promotion ends at any of its steps: nothing after the failed one runs, and pg_promote runs only behind a recorded epoch, a role file
// that says so and a lease.
func TestPromoteInOrder(t *testing.T) {
	boom := errors.New("crash")
	for _, c := range []struct {
		fail string
		want []string
	}{
		{"", []string{"epoch", "role 7", "holds", "promote"}},
		{"epoch", []string{"epoch"}},
		{"role", []string{"epoch", "role 7"}},
		{"holds", []string{"epoch", "role 7", "holds", "restore"}},
		{"promote", []string{"epoch", "role 7", "holds", "promote"}},
	} {
		var did []string
		step := func(name string) error {
			did = append(did, name)
			return nil
		}
		err := promoteInOrder(context.Background(), promoteSteps{
			takeEpoch: func(context.Context) (int64, error) {
				_ = step("epoch")
				if c.fail == "epoch" {
					return 0, boom
				}
				return 7, nil
			},
			writePrimary: func(e int64) error {
				did = append(did, "role "+string(rune('0'+e)))
				if c.fail == "role" {
					return boom
				}
				return nil
			},
			holds:       func() bool { _ = step("holds"); return c.fail != "holds" },
			restoreRole: func() { _ = step("restore") },
			promote: func(context.Context) error {
				_ = step("promote")
				if c.fail == "promote" {
					return boom
				}
				return nil
			},
		})
		if (err != nil) != (c.fail != "") || !slices.Equal(did, c.want) {
			t.Errorf("failing %q: %v, did %v", c.fail, err, did)
		}
	}
}

type fakeResumer struct {
	did    []string
	retake error
}

func (f *fakeResumer) Retake(_ context.Context, _ int32, _ lease.EpochRecord, unpromoted, _ []string) error {
	f.did = append(f.did, "retake "+unpromoted[0])
	return f.retake
}

func (f *fakeResumer) Resume(context.Context, int32) error {
	f.did = append(f.did, "resume")
	return nil
}

func TestResumeTakesTheEpochFirst(t *testing.T) {
	for _, retake := range []error{nil, errors.New("no majority")} {
		f := &fakeResumer{retake: retake}
		err := resumeGroup(context.Background(), f, 1, lease.EpochRecord{Epoch: 2, Owner: "b"}, []string{"b"}, nil)
		want := []string{"retake b", "resume"}
		if retake != nil {
			want = want[:1] // the hold stays with its marker: the call is repeated
		}
		if (err != nil) != (retake != nil) || !slices.Equal(f.did, want) {
			t.Errorf("%v: %v %v", retake, err, f.did)
		}
	}
}

func TestLearnCall(t *testing.T) {
	g, err := lease.NewGrantor(clock.NewFake(time.Unix(0, 0)), time.Second, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	call := learnCall(g, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := call(context.Background(), "b", []byte(`{"records":[{"group":0,"epoch":3,"owner":"b"}]}`)); err == nil {
		t.Fatal("no members")
	}
	if _, err := call(context.Background(), "b", []byte(`{"records":[{"group":0,"epoch":3,"owner":"b"}],"members":["a","b"]}`)); err != nil {
		t.Fatal(err)
	}
	if g.Blank() || g.Epochs()[0].Epoch != 3 || !slices.Equal(g.Told(), []string{"a", "b"}) {
		t.Fatalf("%v %v %v", g.Blank(), g.Epochs(), g.Told())
	}
}

type fakeClaimer struct{ claimed []int32 }

func (f *fakeClaimer) ClaimRestored(_ context.Context, group int32) {
	f.claimed = append(f.claimed, group)
}

func TestRestoredClaim(t *testing.T) {
	f := &fakeClaimer{}
	restoredClaim(func() any { return f })(context.Background(), 2)
	restoredClaim(func() any { return nil })(context.Background(), 2)
	if !slices.Equal(f.claimed, []int32{2}) {
		t.Fatal(f.claimed)
	}
}
