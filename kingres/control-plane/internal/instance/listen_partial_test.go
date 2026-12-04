// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"strings"
	"testing"
	"time"
)

// partialBindLog is what PostgreSQL writes when it binds one of two listen addresses and not the other: it goes on, with a warning.
const partialBindLog = "LOG:  starting PostgreSQL\nLOG:  could not bind IPv4 address \"127.0.0.1\": Address already in use\nHINT:  Is another postmaster already running on port 57002? If not, wait a few seconds and retry.\nWARNING:  could not create listen socket for \"127.0.0.1\"\nLOG:  listening on IPv4 address \"127.0.0.3\", port 57002\nLOG:  database system is ready to accept connections\n"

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
