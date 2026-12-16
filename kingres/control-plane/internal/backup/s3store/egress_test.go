// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package s3store

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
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
