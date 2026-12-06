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
	host, port, _ := net.SplitHostPort(addr)
	if port == "" {
		port = "the internal API port"
	}
	var dns *net.DNSError
	var ne net.Error
	low := strings.ToLower(fmt.Sprint(err))
	switch {
	case errors.As(err, &dns):
		return fmt.Sprintf("the name %q cannot be resolved from this server: give an address that this server can resolve and reach", host)
	case errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(low, "connection refused") || strings.Contains(low, "actively refused"):
		return fmt.Sprintf("nothing listens on %s: the internal API of that server is off or on another port; set internal-listen "+
			"(environment KINGRES_INTERNAL_LISTEN, for example 0.0.0.0:8092, the REST port plus one) on every server and restart it", addr)
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) || strings.Contains(low, "i/o timeout"):
		return fmt.Sprintf("%s did not answer in time: a firewall, a security group or a wrong address is the usual cause; "+
			"port %s (the REST port plus one) must be open between the servers", addr, port)
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || strings.Contains(low, "no route to host") || strings.Contains(low, "network is unreachable"):
		return fmt.Sprintf("there is no route from this server to %s: check the address and the network between the servers", addr)
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(fmt.Sprint(err), ErrUnreachable.Error()+": "), addr+": ")
	return fmt.Sprintf("%s cannot be reached: %s", addr, rest)
}
