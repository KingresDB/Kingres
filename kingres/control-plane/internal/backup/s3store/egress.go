// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package s3store

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
)

// ErrAddressRefused is the error for an endpoint address that is link-local (169.254.0.0/16 with the metadata service of a cloud host, fe80::/10),
// multicast, unspecified or one of the other addresses where a cloud host keeps its metadata service (see RefusedAddr). Loopback and private addresses
// stay allowed: an on-premise object store (MinIO) is usually on one of them.
var ErrAddressRefused = errors.New("s3: the endpoint is a link-local, multicast, unspecified or metadata-service address")

var refusedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // "this network"
	netip.MustParsePrefix("100.64.0.0/10"), // shared address space (the metadata service of Alibaba Cloud is 100.100.100.200)
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("168.63.129.16/32"),  // the platform address of Azure (metadata and wire server)
	netip.MustParsePrefix("fd00:ec2::254/128"), // the metadata service of AWS over IPv6
}

// embeddedV4 returns the IPv4 address that a NAT64 (64:ff9b::/96 and the local-use 64:ff9b:1::/48), 6to4 (2002::/16), Teredo (2001::/32, the client address)
// or IPv4-compatible (::a.b.c.d) address carries, so that such an address is judged as the IPv4 address it reaches.
func embeddedV4(a netip.Addr) (netip.Addr, bool) {
	if !a.Is6() {
		return netip.Addr{}, false
	}
	b := a.As16()
	if netip.MustParsePrefix("64:ff9b::/96").Contains(a) {
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	}
	if netip.MustParsePrefix("64:ff9b:1::/48").Contains(a) {
		// RFC 6052 with a prefix of 48 bits: the address is in bytes 6, 7, 9 and 10 (byte 8 is reserved)
		return netip.AddrFrom4([4]byte{b[6], b[7], b[9], b[10]}), true
	}
	if b[0] == 0x20 && b[1] == 0x02 {
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0 && b[3] == 0 {
		// Teredo: the client address is the last 32 bits, each bit inverted
		return netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]}), true
	}
	if netip.MustParsePrefix("::/96").Contains(a) && !a.IsUnspecified() && a != netip.IPv6Loopback() {
		// IPv4-compatible (deprecated); "::" and "::1" are the unspecified and loopback addresses, not an IPv4 address
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	}
	return netip.Addr{}, false
}

// RefusedAddr reports whether an endpoint may not be connected to: link-local, multicast and unspecified addresses, the shared address space 100.64.0.0/10,
// 0.0.0.0/8, 255.255.255.255, the Azure platform address 168.63.129.16 and the AWS IPv6 metadata address. An IPv4-mapped, IPv4-compatible, NAT64 (both prefixes), 6to4 or Teredo address
// is judged as the IPv4 address it stands for.
func RefusedAddr(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return true
	}
	for _, p := range refusedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	if v4, ok := embeddedV4(a); ok {
		return RefusedAddr(v4)
	}
	return false
}

func checkAddr(a netip.Addr) error {
	if RefusedAddr(a) {
		return ErrAddressRefused
	}
	return nil
}

// CheckEndpointHost refuses an endpoint whose host is written as a refused address. A host name is checked when it is dialed: every address it
// resolves to must pass, and the connection goes to the address that was checked.
func CheckEndpointHost(host string) error {
	if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return checkAddr(a)
	}
	return nil
}

// DialContext is the dialer of the clients of an S3 repository (see anchor.DialChecked).
func DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	return anchor.DialChecked(ctx, network, host, port, anchor.DialOptions{Check: checkAddr, CheckLiteral: true})
}

// NewTransport is the transport of an S3 repository: the default transport (so the proxy variables of the environment still apply, and a request that
// goes through a proxy is dialed to the proxy, which is the operator's) with the dialer above and, when tc is not nil, its TLS settings.
func NewTransport(tc *tls.Config) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = DialContext
	if tc != nil {
		t.TLSClientConfig = tc
	}
	return t
}
