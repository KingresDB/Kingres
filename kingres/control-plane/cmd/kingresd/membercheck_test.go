// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type memberFakes struct {
	localCalls, askCalls atomic.Int32
	localAnswer          map[string]bool
	askAnswer            map[string]bool
	askErr               error
	askBlock             chan struct{} // when set, ask waits for it or for its context
	askedLeader          atomic.Value
}

func (f *memberFakes) local(_ context.Context, peer string) (bool, error) {
	f.localCalls.Add(1)
	return f.localAnswer[peer], nil
}

func (f *memberFakes) ask(ctx context.Context, leader, peer string) (bool, error) {
	f.askCalls.Add(1)
	f.askedLeader.Store(leader)
	if f.askBlock != nil {
		select {
		case <-f.askBlock:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if f.askErr != nil {
		return false, f.askErr
	}
	return f.askAnswer[peer], nil
}

// checker makes a memberChecker whose fresh view of the leader is fresh and whose remembered one is known (known "" means "the same as fresh").
func (f *memberFakes) checker(me, fresh, known string) *memberChecker {
	k := func() string {
		if fresh != "" {
			return fresh
		}
		return known
	}
	return newMemberChecker(me, func() string { return fresh }, k, f.local, f.ask)
}

func TestMemberCheckerOnTheLeaderTheOwnListIsTheAuthority(t *testing.T) {
	f := &memberFakes{localAnswer: map[string]bool{"b": true}}
	m := f.checker("a", "a", "")
	if ok, err := m.Check(context.Background(), "b"); err != nil || !ok {
		t.Fatalf("a listed member: %v %v", ok, err)
	}
	if ok, err := m.Check(context.Background(), "removed"); err != nil || ok {
		t.Fatalf("a server that is not listed: %v %v", ok, err)
	}
	if f.askCalls.Load() != 0 {
		t.Fatalf("the leader asked someone: %d", f.askCalls.Load())
	}
}

func TestMemberCheckerTheLeaderIsAdmittedByAFollowerWithoutARoundTrip(t *testing.T) {
	f := &memberFakes{} // the follower's own list is empty, as it is in a real cluster
	m := f.checker("b", "a", "")
	if ok, err := m.Check(context.Background(), "a"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if f.askCalls.Load() != 0 || f.localCalls.Load() != 0 {
		t.Fatalf("round trips: ask %d, local %d", f.askCalls.Load(), f.localCalls.Load())
	}
}

// L2 of the review: the remembered last leader (a server whose instance is down) is not a reason to admit a caller without a question.
func TestMemberCheckerARememberedLeaderIsAskedNotTrusted(t *testing.T) {
	f := &memberFakes{askAnswer: map[string]bool{"a": false}}
	m := f.checker("b", "", "a")
	if ok, err := m.Check(context.Background(), "a"); err != nil || ok {
		t.Fatalf("the remembered leader was admitted on its name: %v %v", ok, err)
	}
	if f.askCalls.Load() != 1 || f.askedLeader.Load() != "a" {
		t.Fatalf("ask calls %d, leader %v", f.askCalls.Load(), f.askedLeader.Load())
	}
}

func TestMemberCheckerAFollowerAsksTheLeaderAboutAnotherFollower(t *testing.T) {
	f := &memberFakes{askAnswer: map[string]bool{"c": true}}
	m := f.checker("b", "a", "")
	if ok, err := m.Check(context.Background(), "c"); err != nil || !ok {
		t.Fatalf("a member: %v %v", ok, err)
	}
	if ok, err := m.Check(context.Background(), "removed"); err != nil || ok {
		t.Fatalf("a removed server: %v %v", ok, err)
	}
	if f.askCalls.Load() != 2 || f.localCalls.Load() != 0 {
		t.Fatalf("ask %d, local %d", f.askCalls.Load(), f.localCalls.Load())
	}
}

func TestMemberCheckerFailsClosedWhenTheLeaderCannotBeAsked(t *testing.T) {
	f := &memberFakes{askAnswer: map[string]bool{"c": true}, askErr: errors.New("the leader does not answer")}
	m := f.checker("b", "a", "")
	if ok, err := m.Check(context.Background(), "c"); err == nil || ok {
		t.Fatalf("a member of a leader that cannot be reached must not be admitted: %v %v", ok, err)
	}
}

// L3 of the review: no known leader refuses, it does not use the list of a server that does not hold the system database.
func TestMemberCheckerWithNoKnownLeaderRefuses(t *testing.T) {
	f := &memberFakes{askAnswer: map[string]bool{"c": true}, localAnswer: map[string]bool{"c": true}}
	m := f.checker("b", "", "")
	if ok, err := m.Check(context.Background(), "c"); err == nil || ok {
		t.Fatalf("a server without a leader admitted a caller: %v %v", ok, err)
	}
	if f.askCalls.Load() != 0 || f.localCalls.Load() != 0 {
		t.Fatalf("ask %d, local %d", f.askCalls.Load(), f.localCalls.Load())
	}
}

// L4 of the review: a "no" is remembered for a few seconds per id, a "yes" never.
func TestMemberCheckerRemembersANoBrieflyAndNeverAYes(t *testing.T) {
	f := &memberFakes{askAnswer: map[string]bool{"c": true}}
	m := f.checker("b", "a", "")
	clock := time.Unix(1000, 0)
	m.now = func() time.Time { return clock }
	for i := 0; i < 3; i++ {
		if ok, err := m.Check(context.Background(), "removed"); err != nil || ok {
			t.Fatalf("%v %v", ok, err)
		}
	}
	if f.askCalls.Load() != 1 {
		t.Fatalf("a no asked %d times within its time, want 1", f.askCalls.Load())
	}
	clock = clock.Add(memberNegativeTTL + time.Second)
	if ok, _ := m.Check(context.Background(), "removed"); ok || f.askCalls.Load() != 2 {
		t.Fatalf("after the time the leader is asked again: asks %d", f.askCalls.Load())
	}
	before := f.askCalls.Load()
	for i := 0; i < 3; i++ {
		if ok, err := m.Check(context.Background(), "c"); err != nil || !ok {
			t.Fatalf("%v %v", ok, err)
		}
	}
	if f.askCalls.Load() != before+3 {
		t.Fatalf("a yes was remembered: %d asks for 3 calls", f.askCalls.Load()-before)
	}
	// a server that was refused and is a member a moment later (it joined) is admitted as soon as the no has run out, and a yes is not blocked by an old no of another id
	f.askAnswer["late"] = false
	_, _ = m.Check(context.Background(), "late")
	f.askAnswer["late"] = true
	clock = clock.Add(memberNegativeTTL + time.Second)
	if ok, err := m.Check(context.Background(), "late"); err != nil || !ok {
		t.Fatalf("a server that became a member: %v %v", ok, err)
	}
}

func TestMemberCheckerAnswerThatNeverComesIsRefusedAfterTheTimeout(t *testing.T) {
	f := &memberFakes{askBlock: make(chan struct{})}
	m := f.checker("b", "a", "")
	m.askTimeout = 50 * time.Millisecond
	start := time.Now()
	if ok, err := m.Check(context.Background(), "c"); err == nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("the ask took %s", time.Since(start))
	}
}

func TestMemberCheckerCapsTheQuestionsInFlight(t *testing.T) {
	f := &memberFakes{askBlock: make(chan struct{}), askAnswer: map[string]bool{}}
	m := f.checker("b", "a", "")
	m.sem = make(chan struct{}, 1)
	done := make(chan struct{})
	go func() { _, _ = m.Check(context.Background(), "x"); close(done) }()
	for f.askCalls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := m.Check(ctx, "y"); err == nil {
		t.Fatal("a second question went in beside the first one with a cap of 1")
	}
	if f.askCalls.Load() != 1 {
		t.Fatalf("asks %d", f.askCalls.Load())
	}
	close(f.askBlock)
	<-done
}
