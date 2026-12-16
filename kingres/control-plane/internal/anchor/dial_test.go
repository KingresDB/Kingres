// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package anchor

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

func TestDialCheckedChecksEveryResolvedAddressAndDialsTheCheckedOne(t *testing.T) {
	bad := errors.New("refused")
	check := func(a netip.Addr) error {
		if a.IsLinkLocalUnicast() {
			return bad
		}
		return nil
	}
	var dialed []string
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return nil, errors.New("no network in this test")
	}
	res := func(addrs ...string) func(context.Context, string) ([]netip.Addr, error) {
		return func(context.Context, string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, a := range addrs {
				out = append(out, netip.MustParseAddr(a))
			}
			return out, nil
		}
	}
	// one bad address among the answers refuses the name, and nothing is dialed
	_, err := DialChecked(context.Background(), "tcp", "s3.example", "443", DialOptions{Check: check, Resolve: res("10.0.0.5", "169.254.169.254"), Dial: dial})
	if !errors.Is(err, bad) || len(dialed) != 0 {
		t.Fatalf("err = %v, dialed = %v", err, dialed)
	}
	// a good name is dialed at the address that was checked
	_, _ = DialChecked(context.Background(), "tcp", "s3.example", "443", DialOptions{Check: check, Resolve: res("10.0.0.5"), Dial: dial})
	if len(dialed) != 1 || dialed[0] != "10.0.0.5:443" {
		t.Fatalf("dialed = %v", dialed)
	}
	// a literal is checked only when asked
	if _, err := DialChecked(context.Background(), "tcp", "169.254.169.254", "80", DialOptions{Check: check, CheckLiteral: true, Dial: dial}); !errors.Is(err, bad) {
		t.Fatalf("literal with CheckLiteral: %v", err)
	}
	dialed = nil
	_, _ = DialChecked(context.Background(), "tcp", "169.254.169.254", "80", DialOptions{Check: check, Dial: dial})
	if len(dialed) != 1 {
		t.Fatalf("a literal without CheckLiteral is connected to as written: %v", dialed)
	}
}

// A lookup that answers with no address and no error is an error, not a nil connection with a nil error (review of pull request #93).
func TestDialCheckedRefusesAnEmptyLookup(t *testing.T) {
	c, err := DialChecked(context.Background(), "tcp", "example.invalid", "443", DialOptions{
		Resolve: func(context.Context, string) ([]netip.Addr, error) { return nil, nil },
	})
	if c != nil || !errors.Is(err, ErrNoAddress) {
		t.Fatalf("conn %v, err %v", c, err)
	}
}
