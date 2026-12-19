// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
)

func addrs(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, x := range s {
		out = append(out, netip.MustParseAddr(x))
	}
	return out
}

func testGuard(names map[string][]string, cluster ...string) *Guard {
	return &Guard{
		Resolve: func(_ context.Context, h string) ([]netip.Addr, error) {
			if v, ok := names[h]; ok {
				return addrs(v...), nil
			}
			return nil, errors.New("no such host: secret text of the resolver")
		},
		ClusterAddrs: func(context.Context) ([]netip.Addr, error) { return addrs(cluster...), nil },
		LocalAddrs:   func() ([]netip.Addr, error) { return addrs("192.0.2.77"), nil },
	}
}

func reasonOf(t *testing.T, err error) string {
	t.Helper()
	r, ok := IsRefused(err)
	if !ok {
		t.Fatalf("not a refusal: %v", err)
	}
	return r.Reason
}

// Every class of address that the rule names, typed as a literal: there is no exception for a literal (R3).
func TestLiteralsOfEveryRefusedClass(t *testing.T) {
	g := testGuard(nil, "10.1.1.1", "2001:db8::10")
	for lit, want := range map[string]string{
		"127.0.0.1": ReasonLoopback, "127.5.5.5": ReasonLoopback, "::1": ReasonLoopback, "::ffff:127.0.0.1": ReasonLoopback,
		"169.254.1.1": ReasonLinkLocal, "fe80::1": ReasonLinkLocal, "fe80::1%eth0": ReasonLinkLocal, "::ffff:169.254.1.1": ReasonLinkLocal,
		"0.0.0.0": ReasonUnspecified, "::": ReasonUnspecified, "0.1.2.3": ReasonUnspecified,
		"224.0.0.1": ReasonMulticast, "ff02::1": ReasonMulticast, "255.255.255.255": ReasonMulticast,
		"10.1.1.1": ReasonCluster, "2001:db8::10": ReasonCluster, "::ffff:10.1.1.1": ReasonCluster, "192.0.2.77": ReasonCluster,
	} {
		_, err := g.Check(context.Background(), lit)
		if got := reasonOf(t, err); got != want {
			t.Errorf("%s: reason %q, want %q", lit, got, want)
		}
	}
	// What it allows: public and private addresses of other networks.
	for _, lit := range []string{"8.8.8.8", "10.9.9.9", "172.16.0.5", "192.168.1.1", "2001:db8::1", "fd00::5"} {
		c, err := g.Check(context.Background(), lit)
		if err != nil || len(c.Addrs) != 1 || c.Host != lit {
			t.Errorf("%s: %v %v", lit, c, err)
		}
	}
}

func TestNamesAreResolvedOnceAndEveryAddressMustPass(t *testing.T) {
	calls := 0
	g := testGuard(map[string][]string{
		"db.example.org":    {"203.0.113.5", "203.0.113.6"},
		"two.example.org":   {"203.0.113.5", "127.0.0.1"},
		"inner.example.org": {"203.0.113.5", "10.1.1.1"},
		"meta.example.org":  {"169.254.1.1"},
	}, "10.1.1.1")
	inner := g.Resolve
	g.Resolve = func(ctx context.Context, h string) ([]netip.Addr, error) { calls++; return inner(ctx, h) }
	c, err := g.Check(context.Background(), "db.example.org")
	if err != nil || len(c.Addrs) != 2 || c.HostAddr() != "203.0.113.5" || calls != 1 {
		t.Fatalf("%v %v (lookups %d)", c, err, calls)
	}
	// A name that resolves to two addresses of which one is refused is refused whole, in either order.
	if got := reasonOf(t, errOf(g.Check(context.Background(), "two.example.org"))); got != ReasonLoopback {
		t.Errorf("two.example.org: %s", got)
	}
	if got := reasonOf(t, errOf(g.Check(context.Background(), "inner.example.org"))); got != ReasonCluster {
		t.Errorf("inner.example.org: %s", got)
	}
	if got := reasonOf(t, errOf(g.Check(context.Background(), "meta.example.org"))); got != ReasonLinkLocal {
		t.Errorf("meta.example.org: %s", got)
	}
}

func errOf(_ Checked, err error) error { return err }

func TestUnresolvedAndBadHostsNeverCarryATextOfAnotherSystem(t *testing.T) {
	g := testGuard(nil)
	err := errOf(g.Check(context.Background(), "nowhere.example.org"))
	if reasonOf(t, err) != ReasonUnresolved {
		t.Errorf("%v", err)
	}
	if got := err.Error(); got != "the address is refused (unresolved)" {
		t.Errorf("the message carries the text of the resolver: %q", got)
	}
	for _, h := range []string{"", " ", "a b", "host/path", "user@host", "host?x=1", "[::1]", "host#x", "a\nb", string(make([]byte, 300))} {
		if got := reasonOf(t, errOf(g.Check(context.Background(), h))); got != ReasonBadHost {
			t.Errorf("%q: %s", h, got)
		}
	}
}

// A failure to read the addresses of the cluster refuses the connection; it is not a refusal of the address and not a pass.
func TestTheRuleIsNeverAppliedWithHalfItsInput(t *testing.T) {
	g := testGuard(nil)
	boom := errors.New("catalog unreadable")
	g.ClusterAddrs = func(context.Context) ([]netip.Addr, error) { return nil, boom }
	_, err := g.Check(context.Background(), "8.8.8.8")
	if !errors.Is(err, boom) {
		t.Errorf("%v", err)
	}
	if _, ok := IsRefused(err); ok {
		t.Error("an unreadable catalog is not a refusal of the address")
	}
	g = testGuard(nil)
	g.LocalAddrs = func() ([]netip.Addr, error) { return nil, boom }
	if _, err := g.Check(context.Background(), "8.8.8.8"); !errors.Is(err, boom) {
		t.Errorf("%v", err)
	}
}

type fakeConn struct{ net.Conn }

func TestDialConnectsToTheCheckedAddressOnly(t *testing.T) {
	var dialed []string
	resolved := 0
	g := testGuard(map[string][]string{"db.example.org": {"203.0.113.5", "203.0.113.6"}, "bad.example.org": {"127.0.0.1"}})
	inner := g.Resolve
	g.Resolve = func(ctx context.Context, h string) ([]netip.Addr, error) { resolved++; return inner(ctx, h) }
	g.Dial = func(_ context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, network+" "+addr)
		if addr == "203.0.113.5:5432" {
			return nil, errors.New("first address is down")
		}
		return fakeConn{}, nil
	}
	c, err := g.DialContext(context.Background(), "tcp", "db.example.org:5432")
	if err != nil || c == nil {
		t.Fatalf("%v", err)
	}
	if len(dialed) != 2 || dialed[0] != "tcp 203.0.113.5:5432" || dialed[1] != "tcp 203.0.113.6:5432" || resolved != 1 {
		t.Errorf("dialed %v after %d lookups", dialed, resolved)
	}
	// A refused address is never dialed.
	dialed = nil
	for _, a := range []string{"bad.example.org:5432", "127.0.0.1:5432", "[::1]:5432", "nohost", "db.example.org:0", "db.example.org:99999"} {
		if _, err := g.DialContext(context.Background(), "tcp", a); err == nil {
			t.Errorf("%s was dialed", a)
		}
	}
	if len(dialed) != 0 {
		t.Errorf("dialed %v", dialed)
	}
}

// An IPv6 address that carries an IPv4 address in a form that a gateway turns back is judged by the IPv4 address it carries; the
// addresses of the metadata services and the site-local range are refused by name.
func TestIPv6FormsThatCarryIPv4(t *testing.T) {
	g := testGuard(nil, "10.1.1.1")
	for lit, want := range map[string]string{
		"64:ff9b::a9fe:a9fe":                   ReasonMetadata,  // NAT64 of 169.254.169.254
		"64:ff9b::7f00:1":                      ReasonLoopback,  // NAT64 of 127.0.0.1
		"64:ff9b::a01:101":                     ReasonCluster,   // NAT64 of a cluster address, 10.1.1.1
		"2002:a9fe:a9fe::1":                    ReasonMetadata,  // 6to4 of 169.254.169.254
		"2002:7f00:1::1":                       ReasonLoopback,  // 6to4 of 127.0.0.1
		"2002:a01:101::5":                      ReasonCluster,   // 6to4 of 10.1.1.1
		"::a9fe:a9fe":                          ReasonMetadata,  // IPv4-compatible
		"::7f00:1":                             ReasonLoopback,  // IPv4-compatible 127.0.0.1
		"::ffff:a9fe:a9fe":                     ReasonMetadata,  // mapped
		"fec0::1":                              ReasonSiteLocal, // site-local fec0::/10
		"feff::1":                              ReasonSiteLocal, // the end of fec0::/10
		"fd00:ec2::254":                        ReasonMetadata,  // the IPv6 metadata address of a cloud
		"100.100.100.200":                      ReasonMetadata,  // another cloud's
		"168.63.129.16":                        ReasonMetadata,  // the virtual public address of Azure (the wire server)
		"64:ff9b::a83f:8110":                   ReasonMetadata,  // NAT64 of it
		"169.254.169.254":                      ReasonMetadata,  // the first, now named
		"64:ff9b::ffff:ffff":                   ReasonMulticast, // NAT64 of the broadcast address
		"64:ff9b:1:a9fe:a9:fe00::":             ReasonMetadata,  // local-use NAT64 (RFC 8215) of 169.254.169.254
		"64:ff9b:1:7f00:0:100::":               ReasonLoopback,  // local-use NAT64 of 127.0.0.1
		"2001:0:4136:e378:8000:63bf:5601:5601": ReasonMetadata,  // Teredo of 169.254.169.254
	} {
		_, err := g.Check(context.Background(), lit)
		if got := reasonOf(t, err); got != want {
			t.Errorf("%s: %q, want %q", lit, got, want)
		}
	}
	// What carries a public IPv4 address stays allowed.
	for _, lit := range []string{"64:ff9b::808:808", "2002:808:808::1", "::808:808", "2001:db8::1", "fe7f::1"} {
		if _, err := g.Check(context.Background(), lit); err != nil {
			t.Errorf("%s: %v", lit, err)
		}
	}
}

func TestANilGuardIsSafeAndStillRefuses(t *testing.T) {
	var g *Guard
	if _, err := g.Check(context.Background(), "127.0.0.1"); err == nil {
		t.Error("a nil guard let the loopback by")
	}
	if _, err := g.DialContext(context.Background(), "tcp", "127.0.0.1:5432"); err == nil {
		t.Error("a nil guard dialed the loopback")
	}
}

// The error of a dial names addresses of the other system and is never carried.
func TestADialErrorIsNeverShown(t *testing.T) {
	g := testGuard(map[string][]string{"db.example.org": {"203.0.113.5"}})
	g.Dial = func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial tcp 203.0.113.5:5432: secret text of the network")
	}
	_, err := g.DialContext(context.Background(), "tcp", "db.example.org:5432")
	if err == nil || strings.Contains(err.Error(), "203.0.113") || strings.Contains(err.Error(), "secret") {
		t.Errorf("%v", err)
	}
}
