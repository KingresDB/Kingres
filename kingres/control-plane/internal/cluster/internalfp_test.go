// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
)

// newFingerprintService is a service with a managed instance (stand-in binaries, never run) and a node in the given state.
func newFingerprintService(t *testing.T, state setup.State) *Service {
	t.Helper()
	bin := t.TempDir()
	for _, p := range []string{"initdb", "pg_ctl"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	node, err := setup.Open(filepath.Join(dir, "node"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if state != setup.Uninitialized {
		if err := node.Transition(state, "c1", "c", nil); err != nil {
			t.Fatal(err)
		}
	}
	svc, err := New(Config{DataDir: dir, BinDir: bin, ServerHost: "db1"}, node)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// writePair writes a certificate and its key (or another key) under the names given and returns the fingerprint of the certificate.
func writePair(t *testing.T, dir, certName, keyName string, n pki.Names) string {
	t.Helper()
	c, k, err := pki.NewBootstrapCert(n, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := pki.WriteFile(filepath.Join(dir, certName), c, 0o644); err != nil { //nolint:gosec // a certificate is public
		t.Fatal(err)
	}
	if keyName != "" {
		if err := pki.WriteFile(filepath.Join(dir, keyName), k, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cert, err := pki.ParseCertPEM(c)
	if err != nil {
		t.Fatal(err)
	}
	return pki.Fingerprint(cert.Raw)
}

// The fingerprint a server reports is the one of the certificate its internal listener presents: a certificate of a cluster the server left, which is still on the data
// volume without a key that matches, is not it.
func TestInternalFingerprintIsTheCertificateInUse(t *testing.T) {
	t.Run("an old cluster certificate without its key: the bootstrap certificate", func(t *testing.T) {
		svc := newFingerprintService(t, setup.Uninitialized)
		dir := svc.PKIDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		old := writePair(t, dir, pki.ServerCertFile, "", svc.ServerNames())
		got := svc.InternalFingerprint()
		if got == "" || got == old {
			t.Fatalf("reported %q, the leftover certificate is %q", got, old)
		}
		// the listener makes (or reuses) the same bootstrap certificate
		if _, fp, err := pki.EnsureBootstrapCert(dir, svc.ServerNames(), time.Now()); err != nil || fp != got {
			t.Fatalf("the listener presents %q (%v), reported %q", fp, err, got)
		}
	})
	t.Run("an old cluster certificate with another key: the bootstrap certificate", func(t *testing.T) {
		svc := newFingerprintService(t, setup.Uninitialized)
		dir := svc.PKIDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		old := writePair(t, dir, pki.ServerCertFile, pki.ServerKeyFile, svc.ServerNames())
		// the key of another certificate
		_, k, err := pki.NewBootstrapCert(svc.ServerNames(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := pki.WriteFile(filepath.Join(dir, pki.ServerKeyFile), k, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := svc.InternalFingerprint(); got == "" || got == old {
			t.Fatalf("reported %q, the leftover certificate is %q", got, old)
		}
	})
	t.Run("an old bootstrap certificate that is no pair is replaced, not reported", func(t *testing.T) {
		svc := newFingerprintService(t, setup.Uninitialized)
		dir := svc.PKIDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		old := writePair(t, dir, pki.BootstrapCertFile, "", svc.ServerNames())
		got := svc.InternalFingerprint()
		if got == "" || got == old {
			t.Fatalf("reported %q, the unusable bootstrap certificate is %q", got, old)
		}
		if again := svc.InternalFingerprint(); again != got {
			t.Fatalf("the fingerprint changed from %q to %q", got, again)
		}
	})
	t.Run("a cluster certificate with its key is the one in use", func(t *testing.T) {
		svc := newFingerprintService(t, setup.Standalone)
		dir := svc.PKIDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		want := writePair(t, dir, pki.ServerCertFile, pki.ServerKeyFile, svc.ServerNames())
		if got := svc.InternalFingerprint(); got != want {
			t.Fatalf("reported %q, want %q", got, want)
		}
	})
	t.Run("a member without a usable certificate presents nothing", func(t *testing.T) {
		svc := newFingerprintService(t, setup.Standalone)
		dir := svc.PKIDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writePair(t, dir, pki.ServerCertFile, "", svc.ServerNames())
		if got := svc.InternalFingerprint(); got != "" {
			t.Fatalf("reported %q", got)
		}
		if _, err := os.Stat(filepath.Join(dir, pki.BootstrapCertFile)); err == nil {
			t.Fatal("a bootstrap certificate was made for a member")
		}
	})
}
