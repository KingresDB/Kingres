// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package peerclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
)

type probeTimeoutErr struct{}

func (probeTimeoutErr) Error() string   { return "dial tcp 10.0.0.9:8092: i/o timeout" }
func (probeTimeoutErr) Timeout() bool   { return true }
func (probeTimeoutErr) Temporary() bool { return true }

func wrapped(err error) error { return fmt.Errorf("%w: 10.0.0.9:8092: %w", ErrUnreachable, err) }

func TestExplainUnreachableSaysWhatToDoForEachCause(t *testing.T) {
	const addr = "10.0.0.9:8092"
	cases := []struct {
		name string
		err  error
		want []string
	}{
		{"refused", wrapped(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}),
			[]string{"nothing listens on 10.0.0.9:8092", "internal-listen", "KINGRES_INTERNAL_LISTEN", "REST port plus one", "restart"}},
		{"refused, text only (Windows)", wrapped(errors.New("dial tcp 10.0.0.9:8092: connectex: No connection could be made because the target machine actively refused it.")),
			[]string{"nothing listens on 10.0.0.9:8092", "KINGRES_INTERNAL_LISTEN"}},
		{"timeout", wrapped(&net.OpError{Op: "dial", Net: "tcp", Err: probeTimeoutErr{}}), []string{"did not answer in time", "firewall", "port 8092"}},
		{"deadline of the dial", wrapped(&net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}), []string{"did not answer in time", "firewall"}},
		{"tls handshake timeout", wrapped(errors.New("net/http: TLS handshake timeout")), []string{"was reached", "TLS handshake did not complete"}},
		{"call timeout after connect", wrapped(errors.New("context deadline exceeded (Client.Timeout exceeded while awaiting headers)")), []string{"was reached", "did not finish the call in time"}},
		{"closed", wrapped(errors.New("EOF")), []string{"was reached", "closed before an answer"}},
		{"dns", wrapped(&net.DNSError{Err: "no such host", Name: "db2.example", IsNotFound: true}), []string{`"10.0.0.9"`, "cannot be resolved"}},
		{"no route", wrapped(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.EHOSTUNREACH}), []string{"no route", "10.0.0.9:8092"}},
		{"other", wrapped(errors.New("something odd")), []string{"10.0.0.9:8092 was not answered as the internal API"}},
	}
	for _, c := range cases {
		got := ExplainUnreachable(addr, c.err)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q does not contain %q", c.name, got, w)
			}
		}
	}
}

// A closed port is told at once, with the setting to change, and the error is the one callers test for.
func TestProbeOfAClosedPortSaysTheInternalAPIIsOff(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close() // nothing listens there now
	start := time.Now()
	perr := Probe(context.Background(), addr)
	if !errors.Is(perr, ErrUnreachable) {
		t.Fatalf("probe of a closed port: %v", perr)
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("a refused connection took %s", time.Since(start))
	}
	msg := ExplainUnreachable(addr, perr)
	if !strings.Contains(msg, "nothing listens on "+addr) || !strings.Contains(msg, "KINGRES_INTERNAL_LISTEN") {
		t.Errorf("message %q", msg)
	}
}

func TestProbeOfAListeningPortSucceeds(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if err := Probe(context.Background(), l.Addr().String()); err != nil {
		t.Fatal(err)
	}
}

// The address of a name that does not resolve is told as such (the reserved .invalid top-level domain never resolves).
func TestProbeOfAnUnknownNameIsAResolveFailure(t *testing.T) {
	perr := Probe(context.Background(), "no-such-host.invalid:8092")
	if !errors.Is(perr, ErrUnreachable) {
		t.Fatalf("probe: %v", perr)
	}
	if msg := ExplainUnreachable("no-such-host.invalid:8092", perr); !strings.Contains(msg, "cannot be resolved") {
		t.Errorf("message %q", msg)
	}
}

// No firewall wording for a failure after the connection was made, and no raw error text for it.
func TestExplainUnreachableDoesNotBlameTheNetworkAfterTheConnection(t *testing.T) {
	for _, e := range []string{"net/http: TLS handshake timeout", "x509: certificate signed by unknown authority", "context deadline exceeded (Client.Timeout exceeded)"} {
		got := ExplainUnreachable("10.0.0.9:8092", wrapped(errors.New(e)))
		if strings.Contains(got, "firewall") || strings.Contains(got, "x509") || strings.Contains(got, "unknown authority") {
			t.Errorf("%q: %q", e, got)
		}
	}
	if got := ExplainUnreachable("", errors.New("connection refused")); !strings.Contains(got, "nothing listens on the internal API of that server") {
		t.Errorf("empty address: %q", got)
	}
}
