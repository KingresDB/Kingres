// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package transferconn holds what the live transfer needs to reach another server: the rule for the address that kingresd may connect
// to (rule R3 of the design of phase 24), the record of a connection with its checks, and the secrets of a connection with the
// redaction of every message that could carry one (rule R4). It is the only place where an address of another server is checked.
package transferconn

import (
	"context"
	"errors"
	"fmt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// The reasons that an address is refused. They are the whole of what a refusal says: the text of an error of a resolver or of the other
// server is never passed on.
const (
	ReasonLoopback    = "loopback"
	ReasonLinkLocal   = "link_local"
	ReasonUnspecified = "unspecified"
	ReasonMulticast   = "multicast"
	ReasonCluster     = "cluster_address"
	ReasonUnresolved  = "unresolved"
	ReasonBadHost     = "bad_host"
)

// RefusedError is the refusal of an address (the contract's 422 address_refused).
type RefusedError struct {
	Reason string
	// Address is the address that was refused, when there is one.
	Address string
}

func (e *RefusedError) Error() string {
	if e.Address != "" {
		return fmt.Sprintf("the address %s is refused (%s)", e.Address, e.Reason)
	}
	return "the address is refused (" + e.Reason + ")"
}

// IsRefused reports whether err is the refusal of an address and returns it.
func IsRefused(err error) (*RefusedError, bool) {
	var r *RefusedError
	return r, errors.As(err, &r)
}

// Guard is the egress rule of the live transfer. It is stricter than the rule of the anchor targets (ledgeranchor.Egress) because the
// service unit has no IPAddressDeny and this rule is the only brake on where kingresd connects:
//
//   - a loopback, link-local, unspecified or multicast address is refused whether it is a name that resolved to it or a literal that an
//     administrator typed (no exception: a push to a group primary of the cluster itself would create tables and subscriptions in one
//     of its databases, and a link-local address reaches the metadata service of a cloud host);
//   - so is any address of a server or an instance of this cluster, and any address of an interface of this machine;
//   - a name is resolved once, every address it resolves to must pass (a name that resolves to two addresses of which one is refused is
//     refused), and the connection is made to the address that was checked, so a second lookup cannot change it.
type Guard struct {
	// Resolve is the lookup of a host name (net.DefaultResolver when nil); tests replace it.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// ClusterAddrs lists the addresses of the servers and instances of this cluster (the catalog); nil lists none.
	ClusterAddrs func(ctx context.Context) ([]netip.Addr, error)
	// LocalAddrs lists the addresses of the interfaces of this machine (net.InterfaceAddrs when nil).
	LocalAddrs func() ([]netip.Addr, error)
	// Dial connects to an address that has been checked (a net.Dialer when nil); tests replace it.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Timeout is the dial timeout (10 seconds when zero).
	Timeout time.Duration
	// allow lets a test connect to an address that the rule refuses (a local instance plays the other server); it is not reachable
	// from outside the package.
	allow func(netip.Addr) bool
}

// testAllow is the exception of the cluster tests: it is nil in every build except one made with the tag kingres_testhooks (guard_testhook.go).
var testAllow func(netip.Addr) bool

// Checked is a host whose addresses have all passed the rule.
type Checked struct {
	// Host is the name or the literal that was checked, as written.
	Host string
	// Addrs are the addresses to connect to, in the order of the resolver.
	Addrs []netip.Addr
}

// The addresses of the metadata services of the clouds: refused by name of the address, whatever else is true of it.
var metadataAddrs = []netip.Addr{netip.MustParseAddr("169.254.169.254"), netip.MustParseAddr("fd00:ec2::254"), netip.MustParseAddr("100.100.100.200"), netip.MustParseAddr("168.63.129.16")}

// ReasonMetadata and ReasonSiteLocal are the reasons of the two classes that are named apart.
const (
	ReasonMetadata  = "metadata_service"
	ReasonSiteLocal = "site_local"
)

// embeddedV4 returns the IPv4 address that an IPv6 address carries in the forms that a gateway turns back into IPv4: NAT64 (64:ff9b::/96),
// 6to4 (2002::/16) and the IPv4-compatible form (::a.b.c.d), so that none of them is a way round the rule for the IPv4 classes.
func embeddedV4(a netip.Addr) (netip.Addr, bool) {
	if !a.Is6() {
		return netip.Addr{}, false
	}
	b := a.As16()
	switch {
	case b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && allZero(b[4:12]):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && b[4] == 0x00 && b[5] == 0x01:
		// the local-use NAT64 prefix 64:ff9b:1::/48 (RFC 8215, RFC 6052 with a prefix of 48 bits: the address is in bytes 6, 7, 9 and 10)
		return netip.AddrFrom4([4]byte{b[6], b[7], b[9], b[10]}), true
	case b[0] == 0x20 && b[1] == 0x02:
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	case b[0] == 0x20 && b[1] == 0x01 && b[2] == 0 && b[3] == 0:
		// Teredo (2001::/32): the client address is the last 32 bits, each bit inverted
		return netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]}), true
	case allZero(b[0:12]):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	}
	return netip.Addr{}, false
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func classify(a netip.Addr) string {
	a = a.Unmap()
	for _, m := range metadataAddrs {
		if a == m {
			return ReasonMetadata
		}
	}
	switch {
	case a.IsLoopback():
		return ReasonLoopback
	case a.IsLinkLocalUnicast() || a.Zone() != "":
		return ReasonLinkLocal
	case a.Is6() && a.As16()[0] == 0xfe && a.As16()[1]&0xc0 == 0xc0:
		return ReasonSiteLocal
	case a.IsUnspecified() || (a.Is4() && a.As4()[0] == 0):
		return ReasonUnspecified
	case a.IsMulticast() || (a.Is4() && a == netip.AddrFrom4([4]byte{255, 255, 255, 255})):
		return ReasonMulticast
	}
	if v4, ok := embeddedV4(a); ok {
		if why := classify(v4); why != "" {
			return why
		}
	}
	return ""
}

func (g *Guard) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if g.Resolve != nil {
		return g.Resolve(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (g *Guard) local() ([]netip.Addr, error) {
	if g.LocalAddrs != nil {
		return g.LocalAddrs()
	}
	nets, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, n := range nets {
		if p, err := netip.ParsePrefix(n.String()); err == nil {
			out = append(out, p.Addr())
		}
	}
	return out, nil
}

// Check applies the rule to a host (a name, or a literal address) and returns the addresses to connect to.
func (g *Guard) Check(ctx context.Context, host string) (Checked, error) {
	if g == nil {
		g = &Guard{}
	}
	host = strings.TrimSpace(host)
	if host == "" || len(host) > 253 || strings.ContainsAny(host, " \t\r\n/\\@?#[]") {
		return Checked{}, &RefusedError{Reason: ReasonBadHost}
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		var rerr error
		addrs, rerr = g.resolve(ctx, host)
		if rerr != nil || len(addrs) == 0 {
			// The error of a resolver is not passed on: it is the text of a system that this feature does not control.
			return Checked{}, &RefusedError{Reason: ReasonUnresolved}
		}
	}
	cluster, err := g.clusterSet(ctx)
	if err != nil {
		return Checked{}, err
	}
	out := Checked{Host: host}
	for _, a := range addrs {
		a = a.Unmap()
		if (g.allow != nil && g.allow(a)) || (testAllow != nil && testAllow(a)) {
			out.Addrs = append(out.Addrs, a)
			continue
		}
		if why := classify(a); why != "" {
			return Checked{}, &RefusedError{Reason: why, Address: a.String()}
		}
		if v4, ok := embeddedV4(a); cluster[a] || (ok && cluster[v4]) {
			return Checked{}, &RefusedError{Reason: ReasonCluster, Address: a.String()}
		}
		out.Addrs = append(out.Addrs, a)
	}
	return out, nil
}

// clusterSet is the set of the addresses that belong to this cluster or to this machine. A failure to read it refuses the connection:
// the rule is never applied with half of its input.
func (g *Guard) clusterSet(ctx context.Context) (map[netip.Addr]bool, error) {
	set := map[netip.Addr]bool{}
	if g.ClusterAddrs != nil {
		list, err := g.ClusterAddrs(ctx)
		if err != nil {
			return nil, fmt.Errorf("transferconn: the addresses of the cluster cannot be read: %w", err)
		}
		for _, a := range list {
			set[a.Unmap()] = true
		}
	}
	loc, err := g.local()
	if err != nil {
		return nil, fmt.Errorf("transferconn: the addresses of this machine cannot be read: %w", err)
	}
	for _, a := range loc {
		set[a.Unmap()] = true
	}
	return set, nil
}

// DialContext is the dial function of a library connection: it applies the rule to the host of addr and connects to the address that
// was checked. The host name stays the name for the certificate check (verify-full compares the name, not the address). Pass it as the
// DialFunc of a pgconn.Config.
func (g *Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if g == nil {
		g = &Guard{}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, &RefusedError{Reason: ReasonBadHost}
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, &RefusedError{Reason: ReasonBadHost}
	}
	chk, err := g.Check(ctx, host)
	if err != nil {
		return nil, err
	}
	dial := g.Dial
	if dial == nil {
		t := g.Timeout
		if t == 0 {
			t = 10 * time.Second
		}
		d := &net.Dialer{Timeout: t}
		dial = d.DialContext
	}
	var last error
	for _, a := range chk.Addrs {
		c, err := dial(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return c, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	if last == nil {
		return nil, &DialError{}
	}
	return nil, &DialError{}
}

// HostAddr is the value of the parameter hostaddr of a libpq connection (for pg_dump): the checked addresses' first, beside host, so
// that the connection goes to the address that was checked.
func (c Checked) HostAddr() string {
	if len(c.Addrs) == 0 {
		return ""
	}
	return c.Addrs[0].String()
}

// DialError is a connection that could not be made. The error of the dial (which names addresses and ports of the other system) is not
// carried: a caller shows this text or a code, never the text of the network.
type DialError struct{}

func (*DialError) Error() string { return "the connection to the other server could not be made" }

// ClusterAddrs lists the addresses of the servers of this cluster for the address rule: a server that is an address is taken as it is, a name is resolved, and a name that
// does not resolve adds nothing. servers is the catalog; a catalog that cannot be read is an error, and the rule refuses.
func ClusterAddrs(ctx context.Context, servers func(ctx context.Context) ([]api.Server, error)) ([]netip.Addr, error) {
	list, err := servers(ctx)
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, sv := range list {
		for _, h := range []string{sv.ID, sv.Hostname, sv.Address} {
			if host, _, err := net.SplitHostPort(h); err == nil {
				h = host
			}
			if h == "" {
				continue
			}
			if a, err := netip.ParseAddr(h); err == nil {
				out = append(out, a)
				continue
			}
			if as, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h); err == nil {
				out = append(out, as...)
			}
		}
	}
	return out, nil
}
