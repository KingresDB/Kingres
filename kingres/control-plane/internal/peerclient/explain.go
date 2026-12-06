// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package peerclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
)

// ProbeTimeout bounds the probe of the internal API address of another server (Probe).
const ProbeTimeout = 5 * time.Second

// Probe opens a TCP connection to addr (host:port of an internal API) and closes it again, before any task starts: a server whose
// internal API is off, on another port or behind a firewall is told at once, with ExplainUnreachable, and not as the failure of a step of a task.
// Nothing is sent, so no certificate is looked at here: a pinned fingerprint that does not match is still told by the call that follows.
// The error wraps ErrUnreachable.
func Probe(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrUnreachable, addr, err)
	}
	return c.Close()
}

// ExplainUnreachable says what an operator can do about a transport failure when calling the internal API at addr (host:port): connection
// refused (nothing listens there: the internal API is off or on another port), a timeout (a firewall or a wrong address), a name that does not
// resolve, no route. Anything else keeps the text of the error. The text names addresses and settings, never a credential.
func ExplainUnreachable(addr string, err error) string {
	if addr == "" {
		addr = "the internal API of that server"
	}
	host, port, _ := net.SplitHostPort(addr)
	if port == "" {
		port = "the internal API port"
	}
	var dns *net.DNSError
	var op *net.OpError
	low := strings.ToLower(fmt.Sprint(err))
	// Only a failure of the dial itself is told as a network or firewall problem: a timeout after the connection was made (the TLS handshake, the
	// whole call) means something else, and says so below.
	dialErr := errors.As(err, &op) && op.Op == "dial"
	switch {
	case errors.As(err, &dns):
		return fmt.Sprintf("the name %q cannot be resolved from this server: give an address that this server can resolve and reach", host)
	case errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(low, "connection refused") || strings.Contains(low, "actively refused"):
		return fmt.Sprintf("nothing listens on %s: the internal API of that server is off or on another port; set internal-listen "+
			"(environment KINGRES_INTERNAL_LISTEN, for example 0.0.0.0:8092, the REST port plus one) on every server and restart it", addr)
	case dialErr && (errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(op.Err) || strings.Contains(low, "i/o timeout")):
		return fmt.Sprintf("%s did not answer in time: a firewall, a security group or a wrong address is the usual cause; "+
			"port %s (the REST port plus one) must be open between the servers", addr, port)
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || strings.Contains(low, "no route to host") || strings.Contains(low, "network is unreachable"):
		return fmt.Sprintf("there is no route from this server to %s: check the address and the network between the servers", addr)
	case strings.Contains(low, "tls") || strings.Contains(low, "x509") || strings.Contains(low, "certificate"):
		return fmt.Sprintf("%s was reached, but the TLS handshake did not complete (is that port the internal API of a KingresDB server?)", addr)
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline"):
		return fmt.Sprintf("%s was reached, but it did not finish the call in time", addr)
	case strings.Contains(low, "eof") || strings.Contains(low, "connection reset"):
		return fmt.Sprintf("%s was reached, but the connection was closed before an answer came", addr)
	}
	return fmt.Sprintf("%s was not answered as the internal API of a KingresDB server is", addr)
}
