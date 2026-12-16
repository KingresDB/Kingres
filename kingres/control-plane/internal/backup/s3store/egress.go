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
// multicast or unspecified. Loopback and private addresses stay allowed: an on-premise object store (MinIO) is usually on one of them.
var ErrAddressRefused = errors.New("s3: the endpoint is a link-local, multicast or unspecified address")

// RefusedAddr reports whether an endpoint may not be connected to.
func RefusedAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified()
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
