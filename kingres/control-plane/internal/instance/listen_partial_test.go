// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// partialBindLogFor is what PostgreSQL writes when it binds one of two listen addresses of the port and not the other: it goes on, with a warning.
func partialBindLogFor(port int) string {
	return fmt.Sprintf("LOG:  starting PostgreSQL\nLOG:  could not bind IPv4 address \"127.0.0.1\": Address already in use\n"+
		"HINT:  Is another postmaster already running on port %d? If not, wait a few seconds and retry.\n"+
		"WARNING:  could not create listen socket for \"127.0.0.1\"\nLOG:  listening on IPv4 address \"127.0.0.3\", port %d\n"+
		"LOG:  database system is ready to accept connections\n", port, port)
}

var partialBindLog = partialBindLogFor(57002)

func fastRetries(t *testing.T) {
	t.Helper()
	old := listenRetryPause
	listenRetryPause = time.Millisecond
	t.Cleanup(func() { listenRetryPause = old })
}

// An instance that came up on only some of its listen addresses because another one was taken answers on its socket and not on the address that
// kingresd reads its catalog through: a joined server then knew no leader and refused the leader's calls with 403 for ever (the intermittent "the
// administrator cannot sign in on node 1" of the Docker formation tests). It is stopped and started again.
func TestAStartThatLostAListenAddressIsStoppedAndRepeated(t *testing.T) {
	fastRetries(t)
	fs := &fakeServer{starts: []fakeStart{{log: partialBindLog, ok: true}, {ok: true}}}
	m := newFakeManager(t, fs)
	id := newStandbyDir(t, m, 57002, false)
	if err := m.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fs.events, ","); got != "start,stop,start" {
		t.Fatalf("the instance without an address must be stopped and started again, got %s", got)
	}
	if up, err := m.Running(context.Background(), id); err != nil || !up {
		t.Fatalf("the second start leaves the instance running: %v %v", up, err)
	}
}

// The same through the logging collector, which is where a real server writes (the startup log is empty).
func TestAStartThatLostAListenAddressIsSeenInTheLogDirectory(t *testing.T) {
	fastRetries(t)
	fs := &fakeServer{starts: []fakeStart{{collector: partialBindLog, ok: true}, {ok: true}}}
	m := newFakeManager(t, fs)
	id := newStandbyDir(t, m, 57002, false)
	if err := m.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fs.events, ","); got != "start,stop,start" {
		t.Fatalf("got %s", got)
	}
}

// An address that stays taken is an error that names the port as in use (a new standby then takes another port), and nothing is left running.
func TestAStartThatKeepsLosingAnAddressFails(t *testing.T) {
	fastRetries(t)
	fs := &fakeServer{starts: []fakeStart{{log: partialBindLog, ok: true}}}
	m := newFakeManager(t, fs)
	id := newStandbyDir(t, m, 57002, false)
	err := m.Start(context.Background(), id)
	if err == nil || !IsPortInUse(err) {
		t.Fatalf("want a port-in-use error, got %v", err)
	}
	if got := strings.Join(fs.events, ","); got != "start,stop,start,stop,start,stop" {
		t.Fatalf("got %s", got)
	}
	if up, _ := m.Running(context.Background(), id); up {
		t.Fatal("an instance that lost an address must not be left running")
	}
}

// A clean start, and a start that only lacks an address that is not in use (no IPv6 on the host), are not repeated.
func TestACleanStartIsNotRepeated(t *testing.T) {
	fastRetries(t)
	v6 := "LOG:  could not create IPv6 socket for address \"::1\": Address family not supported by protocol\nLOG:  database system is ready to accept connections\n"
	for name, log := range map[string]string{"clean": "LOG:  ready\n", "no ipv6": v6} {
		fs := &fakeServer{starts: []fakeStart{{log: log, ok: true}}}
		m := newFakeManager(t, fs)
		id := newStandbyDir(t, m, 57002, false)
		if err := m.Start(context.Background(), id); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := strings.Join(fs.events, ","); got != "start" {
			t.Fatalf("%s: got %s", name, got)
		}
	}
}

// A bind failure that names another port (the log directory can be shared with other instances) does not stop an instance that is running.
func TestAForeignBindLineDoesNotRestartTheInstance(t *testing.T) {
	fastRetries(t)
	fs := &fakeServer{starts: []fakeStart{{collector: partialBindLogFor(57999), ok: true}}}
	m := newFakeManager(t, fs)
	id := newStandbyDir(t, m, 57002, false)
	if err := m.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fs.events, ","); got != "start" {
		t.Fatalf("a line about port 57999 must not stop the instance on 57002: %s", got)
	}
}

// An instance that does listen on its address is not stopped even if the log of its start names its port as in use.
func TestAListeningInstanceIsNotRestarted(t *testing.T) {
	fastRetries(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = l.Close() }()
	port := l.Addr().(*net.TCPAddr).Port
	fs := &fakeServer{starts: []fakeStart{{collector: partialBindLogFor(port), ok: true}}}
	m := newFakeManager(t, fs)
	id := newStandbyDir(t, m, port, false)
	if err := m.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fs.events, ","); got != "start" {
		t.Fatalf("an instance that accepts connections on its address stays: %s", got)
	}
}

// The failure of the last try is a port clash by name and does not go through the fallback to the last good configuration (a further start).
func TestTheLastTryIsAPortClashWithoutAFallback(t *testing.T) {
	fastRetries(t)
	fs := &fakeServer{starts: []fakeStart{{log: partialBindLog, ok: true}}}
	m := newFakeManager(t, fs)
	id := newStandbyDir(t, m, 57002, false)
	// a last good file exists, so that the fallback would have something to try
	_ = m.MarkConfigGood(id)
	err := m.Start(context.Background(), id)
	var se *startError
	if err == nil || !errors.As(err, &se) || !se.portInUse || !se.listenLost {
		t.Fatalf("want a listenLost port clash, got %v", err)
	}
	if n := strings.Count(strings.Join(fs.events, ","), "start"); n != listenTries {
		t.Fatalf("%d starts, want %d: %v", n, listenTries, fs.events)
	}
}
