// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package s3store

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/sigv4"
)

func TestNewRefusesLinkLocalMulticastAndUnspecifiedEndpoints(t *testing.T) {
	for _, ep := range []string{"https://169.254.169.254", "https://169.254.1.1:9000", "https://[fe80::1]", "https://[::]", "https://0.0.0.0", "https://224.0.0.1", "https://[ff02::1]"} {
		_, err := New(Config{Endpoint: ep, Region: "r", Bucket: "b", Credentials: sigv4.Credentials{AccessKeyID: "a", SecretAccessKey: "s"}})
		if !errors.Is(err, ErrAddressRefused) {
			t.Errorf("%s: err = %v, want ErrAddressRefused", ep, err)
		}
	}
	for _, ep := range []string{"https://127.0.0.1:9000", "https://10.1.2.3:9000", "https://192.168.0.5", "https://[::1]:9000", "https://minio.internal:9000", "https://s3.example.com"} {
		if _, err := New(Config{Endpoint: ep, Region: "r", Bucket: "b", Credentials: sigv4.Credentials{AccessKeyID: "a", SecretAccessKey: "s"}}); err != nil {
			t.Errorf("%s: %v", ep, err)
		}
	}
}

// The dial of the default client refuses the address of the metadata service before any packet leaves, and still reaches loopback.
func TestTheDialOfTheClientRefusesLinkLocalAndKeepsLoopback(t *testing.T) {
	if _, err := DialContext(context.Background(), "tcp", "169.254.169.254:80"); !errors.Is(err, ErrAddressRefused) {
		t.Fatalf("link-local dial: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	c, err := DialContext(context.Background(), "tcp", net.JoinHostPort(host, port))
	if err != nil {
		t.Fatalf("loopback dial: %v", err)
	}
	_ = c.Close()
	cl := &http.Client{Transport: NewTransport(nil)}
	if _, err := cl.Get("http://169.254.169.254/latest/meta-data/"); err == nil || !errors.Is(err, ErrAddressRefused) {
		t.Fatalf("request to the metadata address: %v", err)
	}
}

// The block list covers the other places where a cloud host keeps its metadata service, and an address that stands for an IPv4 address is judged as that address
// (review of pull request #93).
func TestRefusedAddrCoversMetadataAddressesAndEmbeddedIPv4(t *testing.T) {
	for _, s := range []string{
		"100.100.100.200", "100.64.0.1", "100.127.255.255", "0.1.2.3", "255.255.255.255", "168.63.129.16", "fd00:ec2::254",
		"64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1", "::ffff:169.254.169.254", "64:ff9b::6464:64c8",
		"::a9fe:a9fe", "::6464:64c8", "2001:0:4136:e378:8000:63bf:5601:5601", "64:ff9b:1:a9fe:a9:fe00::",
	} {
		if !RefusedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s was not refused", s)
		}
	}
	for _, s := range []string{"127.0.0.1", "10.0.0.5", "192.168.1.9", "100.128.0.1", "93.184.216.34", "fd00:ec3::254", "64:ff9b::7f00:1", "2002:0a00:0001::1", "2001:db8::1",
		"::1", "::7f00:1", "2001:0:4136:e378:8000:63bf:f5ff:fffe", "64:ff9b:1:7f00:0:100::"} {
		if RefusedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s was refused", s)
		}
	}
}
