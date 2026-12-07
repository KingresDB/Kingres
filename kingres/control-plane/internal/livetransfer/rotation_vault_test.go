// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

func (l *memLink) Next(_ context.Context, id int64) (string, int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.next[id], l.gen[id], nil
}

func (l *memLink) ReserveNext(_ context.Context, id int64, s string, gen int) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.next == nil {
		l.next, l.gen = map[int64]string{}, map[int64]int{}
	}
	if l.next[id] != "" {
		return false, nil
	}
	l.next[id], l.gen[id] = s, gen
	return true, nil
}

func (l *memLink) ClearNext(_ context.Context, id int64, s string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.next[id] == s {
		delete(l.next, id)
		delete(l.gen, id)
	}
	return nil
}

func (l *memLink) Promote(_ context.Context, id int64, s string, gen int) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur := l.rgen[id]
	if cur < 1 {
		cur = 1
	}
	if l.next[id] != s || l.gen[id] != gen || cur != gen-1 {
		return false, nil
	}
	l.m[id] = s
	if l.rgen == nil {
		l.rgen = map[int64]int{}
	}
	l.rgen[id] = gen
	delete(l.next, id)
	delete(l.gen, id)
	return true, nil
}

type memPending struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (p *memPending) Mark(_ context.Context, id string, _ secretstore.Kind) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ids == nil {
		p.ids = map[string]bool{}
	}
	p.ids[id] = true
	return nil
}

func (p *memPending) Clear(_ context.Context, ids ...string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range ids {
		delete(p.ids, id)
	}
	return nil
}

func rotParams(gen int) RoleParams {
	p := roleParams()
	p.Role, _ = RoleNameGen(42, gen)
	return p
}

func rotatingVault(t *testing.T) (*RoleVault, *memLink, *memPending) {
	t.Helper()
	v, link, _, _ := roleVault(t)
	pend := &memPending{}
	v.Rot, v.Pending = link, pend
	return v, link, pend
}

func TestRotationMakesANewSecretUnderANewBindingAndSwitchesThenRemovesTheOld(t *testing.T) {
	ctx := context.Background()
	v, link, pend := rotatingVault(t)
	first, err := v.Ensure(ctx, rotParams(1))
	if err != nil {
		t.Fatal(err)
	}
	oldID, _ := link.Get(ctx, 42)
	pw, err := v.BeginRotation(ctx, rotParams(2), 2)
	if err != nil || pw == first || len(pw) < 40 {
		t.Fatalf("%q %v", pw, err)
	}
	nextID, _, _ := link.Next(ctx, 42)
	if nextID == "" || nextID == oldID || !pend.ids[nextID] {
		t.Fatalf("the new id %q is not named and on the list", nextID)
	}
	// still the old password for the old role until the commit; the new one is not the transfer's yet
	if got, err := v.Open(ctx, rotParams(1)); err != nil || got != first {
		t.Fatalf("the old role's password changed before the commit: %v", err)
	}
	// a resume reads the same password, never a third
	again, err := v.BeginRotation(ctx, rotParams(2), 2)
	if err != nil || again != pw {
		t.Fatalf("a repeated Begin made another password: %v", err)
	}
	if err := v.CommitRotation(ctx, rotParams(2), 2); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Open(ctx, rotParams(2)); err != nil || got != pw {
		t.Fatalf("the committed password does not open: %v", err)
	}
	if cur, _ := link.Get(ctx, 42); cur != nextID {
		t.Errorf("the record names %q, want %q", cur, nextID)
	}
	if _, err := v.Open(ctx, rotParams(1)); !errors.Is(err, secretstore.ErrBindingMismatch) {
		t.Errorf("the old binding still opens the new secret: %v", err)
	}
	if pend.ids[oldID] {
		t.Error("the old secret was removed and is still on the list")
	}
	// the old secret is gone from the store
	if _, err := v.Local.Open(oldID, secretstore.KindTransferRole, rotParams(1).Binding()); err == nil {
		t.Error("the old secret still opens")
	}
	// a second commit after it was done is not an error
	if err := v.CommitRotation(ctx, rotParams(2), 2); err != nil {
		t.Errorf("a repeated commit: %v", err)
	}
}

func TestRotationThatFailsToWriteLeavesNoReservationAndTheOldSecretInForce(t *testing.T) {
	ctx := context.Background()
	v, link, _ := rotatingVault(t)
	first, err := v.Ensure(ctx, rotParams(1))
	if err != nil {
		t.Fatal(err)
	}
	bad := rotParams(2)
	bad.ClusterRoot = "not a digest"
	if _, err := v.BeginRotation(ctx, bad, 2); err == nil {
		t.Fatal("a secret was written for a binding that the store refuses")
	}
	if id, _, _ := link.Next(ctx, 42); id != "" {
		t.Errorf("the reservation %q stays", id)
	}
	if got, err := v.Open(ctx, rotParams(1)); err != nil || got != first {
		t.Errorf("the password in force changed: %v", err)
	}
}

func TestRotationCommitWithoutABeginIsRefused(t *testing.T) {
	v, _, _ := rotatingVault(t)
	if _, err := v.Ensure(context.Background(), rotParams(1)); err != nil {
		t.Fatal(err)
	}
	if err := v.CommitRotation(context.Background(), rotParams(2), 2); err == nil {
		t.Fatal("a commit without a rotation switched the record")
	}
	v.Rot = nil
	if _, err := v.BeginRotation(context.Background(), rotParams(2), 2); err == nil || !strings.Contains(err.Error(), "cannot rotate") {
		t.Fatalf("%v", err)
	}
}

func (l *memLink) Generation(_ context.Context, id int64) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if g := l.rgen[id]; g > 1 {
		return g, nil
	}
	return 1, nil
}

// A run that was opened at generation 1 and finds the record at generation 2 must not begin a rotation to generation 2 again (review M1); a begin for any generation
// but the next one is refused.
func TestBeginRotationRefusesAGenerationThatIsNotTheNext(t *testing.T) {
	ctx := context.Background()
	v, _, _ := rotatingVault(t)
	if _, err := v.Ensure(ctx, rotParams(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := v.BeginRotation(ctx, rotParams(3), 3); !errors.Is(err, ErrRotationStale) {
		t.Fatalf("a skipped generation: %v", err)
	}
	if _, err := v.BeginRotation(ctx, rotParams(2), 2); err != nil {
		t.Fatal(err)
	}
	if err := v.CommitRotation(ctx, rotParams(2), 2); err != nil {
		t.Fatal(err)
	}
	// the record is at generation 2 now: a run that still holds generation 1 asks for 2 again and is refused
	if _, err := v.BeginRotation(ctx, rotParams(2), 2); !errors.Is(err, ErrRotationStale) {
		t.Fatalf("a run that was overtaken made a second password for generation 2: %v", err)
	}
}

// A rotation that was begun and never committed leaves a reserved secret; the removal of the transfer takes it too (review L5b).
func TestRemoveDeletesTheReservedSecretOfARotationThatWasNeverCommitted(t *testing.T) {
	ctx := context.Background()
	v, link, pend := rotatingVault(t)
	if _, err := v.Ensure(ctx, rotParams(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := v.BeginRotation(ctx, rotParams(2), 2); err != nil {
		t.Fatal(err)
	}
	nid, _, _ := link.Next(ctx, 42)
	if nid == "" {
		t.Fatal("no reservation")
	}
	if err := v.Remove(ctx, 42); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := link.Next(ctx, 42); again != "" {
		t.Errorf("the reservation %q is still named", again)
	}
	if pend.ids[nid] {
		t.Errorf("the reserved secret is still on the pending list")
	}
	if _, err := v.open(nid, rotParams(2)); !errors.Is(err, secretstore.ErrNotFound) {
		t.Errorf("the reserved secret is still stored: %v", err)
	}
}

// A commit that loses to another run releases its reservation and removes its secret, so that no later rotation is refused for it (review N7).
func TestACommitThatLosesTheRaceReleasesItsReservation(t *testing.T) {
	ctx := context.Background()
	v, link, pend := rotatingVault(t)
	if _, err := v.Ensure(ctx, rotParams(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := v.BeginRotation(ctx, rotParams(2), 2); err != nil {
		t.Fatal(err)
	}
	nid, _, _ := link.Next(ctx, 42)
	link.mu.Lock()
	link.rgen = map[int64]int{42: 2} // another run switched the record to generation 2
	link.mu.Unlock()
	if err := v.CommitRotation(ctx, rotParams(2), 2); !errors.Is(err, ErrRotationStale) {
		t.Fatalf("%v", err)
	}
	if again, _, _ := link.Next(ctx, 42); again != "" {
		t.Errorf("the reservation %q stayed", again)
	}
	if _, err := v.open(nid, rotParams(2)); !errors.Is(err, secretstore.ErrNotFound) {
		t.Errorf("the secret of the lost rotation is still stored: %v", err)
	}
	_ = pend
}
