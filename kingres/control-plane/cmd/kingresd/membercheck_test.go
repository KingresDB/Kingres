// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"testing"
)

type memberFakes struct {
	localCalls, askCalls int
	localAnswer          map[string]bool
	askAnswer            map[string]bool
	askErr               error
}

func (f *memberFakes) local(_ context.Context, peer string) (bool, error) {
	f.localCalls++
	return f.localAnswer[peer], nil
}

func (f *memberFakes) ask(_ context.Context, leader, peer string) (bool, error) {
	f.askCalls++
	if f.askErr != nil {
		return false, f.askErr
	}
	return f.askAnswer[peer], nil
}

func TestMemberCheckerOnTheLeaderTheOwnListIsTheAuthority(t *testing.T) {
	f := &memberFakes{localAnswer: map[string]bool{"b": true}}
	m := memberChecker("a", func() string { return "a" }, f.local, f.ask)
	if ok, err := m(context.Background(), "b"); err != nil || !ok {
		t.Fatalf("a listed member: %v %v", ok, err)
	}
	if ok, err := m(context.Background(), "removed"); err != nil || ok {
		t.Fatalf("a server that is not listed: %v %v", ok, err)
	}
	if f.askCalls != 0 {
		t.Fatalf("the leader asked someone: %d", f.askCalls)
	}
}

func TestMemberCheckerTheLeaderIsAdmittedByAFollowerWithoutARoundTrip(t *testing.T) {
	f := &memberFakes{} // the follower's own list is empty, as it is in a real cluster
	m := memberChecker("b", func() string { return "a" }, f.local, f.ask)
	if ok, err := m(context.Background(), "a"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if f.askCalls != 0 || f.localCalls != 0 {
		t.Fatalf("round trips: ask %d, local %d", f.askCalls, f.localCalls)
	}
}

func TestMemberCheckerAFollowerAsksTheLeaderAboutAnotherFollower(t *testing.T) {
	f := &memberFakes{askAnswer: map[string]bool{"c": true}}
	m := memberChecker("b", func() string { return "a" }, f.local, f.ask)
	if ok, err := m(context.Background(), "c"); err != nil || !ok {
		t.Fatalf("a member: %v %v", ok, err)
	}
	// a removed server: the leader says no, the call is refused
	if ok, err := m(context.Background(), "removed"); err != nil || ok {
		t.Fatalf("a removed server: %v %v", ok, err)
	}
	if f.askCalls != 2 || f.localCalls != 0 {
		t.Fatalf("ask %d, local %d", f.askCalls, f.localCalls)
	}
}

func TestMemberCheckerFailsClosedWhenTheLeaderCannotBeAsked(t *testing.T) {
	f := &memberFakes{askAnswer: map[string]bool{"c": true}, askErr: errors.New("the leader does not answer")}
	m := memberChecker("b", func() string { return "a" }, f.local, f.ask)
	if ok, err := m(context.Background(), "c"); err == nil || ok {
		t.Fatalf("a member of a leader that cannot be reached must not be admitted: %v %v", ok, err)
	}
}

func TestMemberCheckerWithNoKnownLeaderUsesTheOwnListOnly(t *testing.T) {
	f := &memberFakes{askAnswer: map[string]bool{"c": true}}
	m := memberChecker("b", func() string { return "" }, f.local, f.ask)
	if ok, err := m(context.Background(), "c"); err != nil || ok {
		t.Fatalf("a follower without a leader admitted a caller from nowhere: %v %v", ok, err)
	}
	if f.askCalls != 0 {
		t.Fatalf("asked %d", f.askCalls)
	}
}
