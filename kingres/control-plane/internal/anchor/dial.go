// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package anchor

import (
	"context"
	"errors"
	"net"
	"net/netip"
)

// DialOptions are the parts of DialChecked that a caller sets.
type DialOptions struct {
	// Check returns an error for an address that must not be dialed (nil: fine). It sees every address a host name resolves to, and the address of a
	// host written as an IP literal when CheckLiteral is set.
	Check func(netip.Addr) error
	// CheckLiteral applies Check to a host that is written as an IP address. Without it such a host is connected to as written: the operator
	// named it (the egress rule of the ledger anchors).
	CheckLiteral bool
	// ResolveFailed is the error for a host name that did not resolve (the lookup error is not passed on).
	ResolveFailed func() error
	// Resolve is the lookup of a host name (net.DefaultResolver when nil); tests replace it.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial connects to an address that has been checked (a net.Dialer when nil); tests replace it.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// ErrNoAddress is the error of a host name whose lookup answered with no address (and no error) when the caller has no ResolveFailed error of its own.
var ErrNoAddress = errors.New("anchor: the host name resolved to no address")

// DialChecked connects to host:port. A host that is a name is resolved here, every address it resolves to must pass Check, and the connection is
// made to an address that was checked, so a second lookup cannot lead somewhere else (DNS rebinding).
func DialChecked(ctx context.Context, network, host, port string, o DialOptions) (net.Conn, error) {
	dial := o.Dial
	if dial == nil {
		d := &net.Dialer{Timeout: DefaultDialTimeout}
		dial = d.DialContext
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if o.CheckLiteral && o.Check != nil {
			if cerr := o.Check(ip.Unmap()); cerr != nil {
				return nil, cerr
			}
		}
		return dial(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	resolve := o.Resolve
	if resolve == nil {
		resolve = func(ctx context.Context, h string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		}
	}
	addrs, err := resolve(ctx, host)
	if err != nil || len(addrs) == 0 {
		if o.ResolveFailed != nil {
			return nil, o.ResolveFailed()
		}
		if err == nil {
			// a lookup that answers with no address and no error must not become a nil connection with a nil error
			err = ErrNoAddress
		}
		return nil, err
	}
	if o.Check != nil {
		for _, a := range addrs {
			if cerr := o.Check(a.Unmap()); cerr != nil {
				return nil, cerr
			}
		}
	}
	var last error
	for _, a := range addrs {
		c, err := dial(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
		if err == nil {
			return c, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}
