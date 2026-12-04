// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
)

func TestAnyProbeFails(t *testing.T) {
	ok := func(context.Context) error { return nil }
	bad := func(context.Context) error { return errors.New("refused") }
	for _, tc := range []struct {
		name   string
		probes []func(context.Context) error
		want   bool
	}{{"none", nil, false}, {"all answer", []func(context.Context) error{ok, ok}, false}, {"the second fails", []func(context.Context) error{ok, bad}, true}} {
		if got := anyProbeFails(context.Background(), tc.probes...); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// A system DSN whose TCP address nothing listens on is a probe that fails, as the instance with a lost listen address is for the store, while a
// service connection over the unix socket would work.
func TestCatalogRouteProbeFailsOnAnAddressNobodyListensOn(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close() // the port is free again: connection refused
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dsn, err := pgconninfo.Format(
		pgconninfo.Pair{Key: "host", Value: "127.0.0.1"},
		pgconninfo.Pair{Key: "port", Value: strconv.Itoa(port)},
		pgconninfo.Pair{Key: "dbname", Value: "kingres_system"},
		pgconninfo.Pair{Key: "user", Value: "kingresd"},
		pgconninfo.Pair{Key: "sslmode", Value: "disable"},
		pgconninfo.Pair{Key: "connect_timeout", Value: "2"},
	)
	if err != nil {
		t.Fatal(err)
	}
	probe := catalogRouteProbe(func() string { return dsn })
	if err := probe(ctx); err == nil {
		t.Fatal("a refused connection must fail the probe")
	}
	if !anyProbeFails(ctx, func(context.Context) error { return nil }, probe) {
		t.Fatal("a server whose catalog route is refused is unavailable even if its socket answers")
	}
}

func fakeAvailability(socket, tcp error, socketCalls, tcpCalls *int) *availability {
	return &availability{
		waiting: func() bool { return false },
		running: func(context.Context) (bool, error) { return true, nil },
		socket:  func(context.Context) error { *socketCalls++; return socket },
		tcp:     func(context.Context) error { *tcpCalls++; return tcp },
		cache:   probeCache{ttl: time.Hour},
	}
}

// The real readiness check: the socket answers and the TCP route of the store is refused, which is a server that cannot read its catalog: unavailable
// (503 for the leader's calls), not "ready" (which turned an unknown leader into a 403 for good).
func TestAvailabilityIsFalseWhenTheTCPRouteFailsAndTheSocketWorks(t *testing.T) {
	var s, c int
	a := fakeAvailability(nil, errors.New("connection refused"), &s, &c)
	if !a.unavailable() {
		t.Fatal("a refused TCP route must make the server unavailable")
	}
	var s2, c2 int
	if fakeAvailability(nil, nil, &s2, &c2).unavailable() {
		t.Fatal("both routes answer: available")
	}
	// The lease wait and a stopped instance still decide first.
	a = fakeAvailability(nil, nil, &s, &c)
	a.waiting = func() bool { return true }
	if !a.unavailable() {
		t.Fatal("a held-back instance is unavailable")
	}
	a = fakeAvailability(nil, nil, &s, &c)
	a.running = func(context.Context) (bool, error) { return false, nil }
	if !a.unavailable() {
		t.Fatal("a stopped instance is unavailable")
	}
}

// TCP is probed only when the socket answered, and the answer is kept for the time to live (a peer asks every second).
func TestAvailabilityProbesTCPOnlyAfterTheSocketAndCachesTheAnswer(t *testing.T) {
	var s, c int
	a := fakeAvailability(errors.New("no socket"), nil, &s, &c)
	if !a.unavailable() || s != 1 || c != 0 {
		t.Fatalf("socket failed: sockets %d, tcp %d", s, c)
	}
	var s2, c2 int
	now := time.Unix(1000, 0)
	b := fakeAvailability(nil, nil, &s2, &c2)
	b.cache = probeCache{ttl: 1500 * time.Millisecond, now: func() time.Time { return now }}
	for i := 0; i < 5; i++ {
		if b.unavailable() {
			t.Fatal("available")
		}
	}
	if s2 != 1 || c2 != 1 {
		t.Fatalf("five calls inside the time to live made %d socket and %d tcp probes", s2, c2)
	}
	now = now.Add(2 * time.Second)
	b.unavailable()
	if s2 != 2 || c2 != 2 {
		t.Fatalf("after the time to live the probes run again: %d %d", s2, c2)
	}
}

// A promotion of the map group moves the system DSN: the kept answer is about the old route and is dropped.
func TestAvailabilityDropsTheCachedAnswerWhenTheSystemDSNChanges(t *testing.T) {
	var s, c int
	dsn := "host=a"
	a := fakeAvailability(nil, nil, &s, &c)
	a.dsn = func() string { return dsn }
	a.unavailable()
	a.unavailable()
	if s != 1 {
		t.Fatalf("the second call must use the kept answer: %d probes", s)
	}
	dsn = "host=b"
	a.unavailable()
	if s != 2 || c != 2 {
		t.Fatalf("a new DSN must be probed at once: %d socket, %d tcp probes", s, c)
	}
}
