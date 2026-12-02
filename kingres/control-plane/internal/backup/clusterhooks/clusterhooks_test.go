// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterhooks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/seqmargin"
)

// fakeCluster is a cluster of three groups on two servers; the map group (0) is on a.
type fakeCluster struct {
	mu        sync.Mutex
	prim      map[int]string
	calls     []string
	sessions  map[int]int // sessions left per group; each Quiesce ends one
	quiesceEr map[int]error
	raiseErr  error
	seqs      map[int][]Sequence
	raised    map[int][]Sequence
}

func newFake() *fakeCluster {
	return &fakeCluster{prim: map[int]string{0: "a", 1: "b", 2: "a"}, sessions: map[int]int{}, quiesceEr: map[int]error{}, raised: map[int][]Sequence{},
		seqs: map[int][]Sequence{1: {{Database: "shop", Schema: "public", Name: "orders_id_seq", Value: 250}}, 2: {{Database: "shop", Schema: "public", Name: "items_id_seq", Value: 40}}}}
}

func (f *fakeCluster) note(s string) { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }

func (f *fakeCluster) Primaries(context.Context) (map[int]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int]string{}
	for g, s := range f.prim {
		out[g] = s
	}
	return out, nil
}
func (f *fakeCluster) Quiesce(_ context.Context, server string, g int) (int, error) {
	f.note(fmt.Sprintf("quiesce %d@%s", g, server))
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.quiesceEr[g]; err != nil {
		return 0, err
	}
	if f.sessions[g] > 0 {
		f.sessions[g]--
	}
	return f.sessions[g], nil
}
func (f *fakeCluster) Unquiesce(_ context.Context, server string, g int) error {
	f.note(fmt.Sprintf("unquiesce %d@%s", g, server))
	return nil
}
func (f *fakeCluster) ReadSequences(_ context.Context, _ string, g int) ([]Sequence, error) {
	return f.seqs[g], nil
}
func (f *fakeCluster) RaiseSequences(_ context.Context, server string, g int, to []Sequence) error {
	f.note(fmt.Sprintf("raise %d@%s", g, server))
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.raiseErr != nil {
		return f.raiseErr
	}
	f.raised[g] = to
	return nil
}

func hooks(f *fakeCluster) *Hooks {
	return &Hooks{C: f, HoldWait: 200 * time.Millisecond, Poll: time.Millisecond}
}

// Every group is held, the map group too, the groups in order; a group whose sessions end slowly is asked again until none is left.
func TestEveryGroupIsHeldAndTheSessionsAreAskedAgainUntilNoneIsLeft(t *testing.T) {
	f := newFake()
	f.sessions[1] = 3
	if err := hooks(f).Hold(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ","); got != "quiesce 0@a,quiesce 1@b,quiesce 1@b,quiesce 1@b,quiesce 2@a" {
		t.Fatalf("%s", got)
	}
}

// A group whose sessions will not end fails the hold with its name and a group that cannot be held fails it too; the clients of every group that was touched are let in by
// Release, which also lets in the primaries that run now (the memory of what was held does not survive a restart of the manager).
func TestAHoldThatFailsNamesTheGroupAndReleaseLetsInEveryPrimary(t *testing.T) {
	f := newFake()
	f.sessions[2] = 1 << 30
	h := hooks(f)
	err := h.Hold(context.Background())
	if !errors.Is(err, ErrSessionsRemain) || !strings.Contains(err.Error(), "group 2 on a") {
		t.Fatalf("%v", err)
	}
	f.calls = nil
	if err := h.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ","); got != "unquiesce 0@a,unquiesce 1@b,unquiesce 2@a" {
		t.Fatalf("%s", got)
	}
	// a hold that was lost with a restart of the manager: nothing is remembered, and every primary is still let in
	f.calls = nil
	if err := (&Hooks{C: f}).Release(context.Background()); err != nil || len(f.calls) != 3 {
		t.Fatalf("%v %v", err, f.calls)
	}
	f2 := newFake()
	f2.quiesceEr[1] = errors.New("no primary runs here")
	if err := hooks(f2).Hold(context.Background()); err == nil || !strings.Contains(err.Error(), "group 1") {
		t.Fatalf("%v", err)
	}
}

// A release that fails for one group lets in the others and says which failed.
func TestAReleaseThatFailsForOneGroupLetsInTheOthers(t *testing.T) {
	f := newFake()
	bad := &unquiesceFails{fakeCluster: f, group: 1}
	if err := (&Hooks{C: bad}).Release(context.Background()); err == nil || !strings.Contains(err.Error(), "group 1") {
		t.Fatalf("%v", err)
	}
	if got := strings.Join(f.calls, ","); got != "unquiesce 0@a,unquiesce 1@b,unquiesce 2@a" {
		t.Fatalf("%s", got)
	}
}

type unquiesceFails struct {
	*fakeCluster
	group int
}

func (u *unquiesceFails) Unquiesce(ctx context.Context, server string, g int) error {
	_ = u.fakeCluster.Unquiesce(ctx, server, g)
	if g == u.group {
		return errors.New("the instance does not answer")
	}
	return nil
}

// The readings of every primary are one reading, keyed by group, database, schema and name; the raises go to the primary of their own group and only the ones that change a
// sequence are sent.
func TestTheSequencesAreReadFromEveryPrimaryAndRaisedOnTheirOwn(t *testing.T) {
	f := newFake()
	h := hooks(f)
	r, err := h.Sequences(context.Background())
	if err != nil || len(r) != 2 || r[seqmargin.Key{Group: 1, Database: "shop", Schema: "public", Name: "orders_id_seq"}].Last != 250 || r[seqmargin.Key{Group: 2, Database: "shop", Schema: "public", Name: "items_id_seq"}].Last != 40 {
		t.Fatalf("%v %v", r, err)
	}
	k1 := seqmargin.Key{Group: 1, Database: "shop", Schema: "public", Name: "orders_id_seq"}
	k2 := seqmargin.Key{Group: 2, Database: "shop", Schema: "public", Name: "items_id_seq"}
	raises := []seqmargin.Raise{{Key: k1, Restored: 100, Final: 250, To: 1250}, {Key: k2, Restored: 5000, Final: 40, To: 5000}} // the second is not raised: restored is ahead
	if err := h.RaiseSequences(context.Background(), raises); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ","); got != "raise 1@b" || len(f.raised[1]) != 1 || f.raised[1][0].Value != 1250 || len(f.raised[2]) != 0 {
		t.Fatalf("%s %+v", got, f.raised)
	}
	// nothing to raise is no call at all
	f.calls = nil
	if err := h.RaiseSequences(context.Background(), nil); err != nil || len(f.calls) != 0 {
		t.Fatalf("%v %v", err, f.calls)
	}
	// a group with sequences to raise and no primary: the values would be handed out again
	delete(f.prim, 1)
	if err := h.RaiseSequences(context.Background(), raises); err == nil || !strings.Contains(err.Error(), "group 1") {
		t.Fatalf("%v", err)
	}
	f.prim[1], f.raiseErr = "b", errors.New("the instance refused")
	if err := h.RaiseSequences(context.Background(), raises); err == nil || !strings.Contains(err.Error(), "group 1 on b") {
		t.Fatalf("%v", err)
	}
}
