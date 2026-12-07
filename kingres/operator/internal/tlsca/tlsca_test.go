// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package tlsca

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func names() []string { return Names("kdb", "db", "kingres-hl", nil) }

func verify(t *testing.T, s State, host string, at time.Time) error {
	t.Helper()
	leaf, err := parseCert(s.CertPEM)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(s.CACertPEM) {
		t.Fatal("bad CA PEM")
	}
	_, err = leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: pool, CurrentTime: at, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err
}

func TestNames(t *testing.T) {
	got := Names("kdb", "db", "kingres-hl", []string{"db.example.com", "localhost"})
	want := []string{"*.kingres-hl.db.svc", "db.example.com", "kdb-client", "kdb-client.db", "kdb-client.db.svc", "kdb-console", "kdb-console.db", "kdb-console.db.svc", "kingres-hl.db.svc", "localhost"}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%v, want %v", got, want)
		}
	}
}

func TestFreshIssueVerifiesEveryName(t *testing.T) {
	r, err := Ensure("kdb", names(), State{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !r.CAChanged || !r.LeafChanged {
		t.Errorf("%+v", r)
	}
	for _, h := range []string{"localhost", "kdb-0.kingres-hl.db.svc", "kdb-2.kingres-hl.db.svc", "kingres-hl.db.svc", "kdb-client", "kdb-client.db", "kdb-client.db.svc", "kdb-console", "kdb-console.db", "kdb-console.db.svc"} {
		if err := verify(t, r.State, h, t0); err != nil {
			t.Errorf("%s: %v", h, err)
		}
	}
	for _, h := range []string{"kdb-0.other.db.svc", "a.b.kingres-hl.db.svc", "evil.example.com", "kdb-0.kingres-hl.other.svc"} {
		if err := verify(t, r.State, h, t0); err == nil {
			t.Errorf("%s verifies", h)
		}
	}
	// The pair is usable by a TLS server.
	if _, err := tls.X509KeyPair(r.State.CertPEM, r.State.KeyPEM); err != nil {
		t.Errorf("the pair is not usable: %v", err)
	}
	// The leaf is not a CA and holds no CA key.
	leaf, _ := parseCert(r.State.CertPEM)
	if leaf.IsCA {
		t.Errorf("the leaf is a CA")
	}
	if bytes.Contains(r.State.CertPEM, []byte("PRIVATE")) || bytes.Equal(r.State.KeyPEM, r.State.CAKeyPEM) {
		t.Errorf("the leaf certificate or key is the CA key")
	}
	if got := r.NotAfter.Sub(t0); got < LeafLife-time.Hour || got > LeafLife+time.Hour {
		t.Errorf("the leaf lives %v, want two years", got)
	}
}

func TestFreshStateIsLeftAlone(t *testing.T) {
	r1, _ := Ensure("kdb", names(), State{}, t0)
	r2, err := Ensure("kdb", names(), r1.State, t0.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if r2.CAChanged || r2.LeafChanged {
		t.Errorf("a fresh state was rewritten: %+v", r2)
	}
	if !bytes.Equal(r2.State.CertPEM, r1.State.CertPEM) || !bytes.Equal(r2.State.KeyPEM, r1.State.KeyPEM) {
		t.Errorf("the leaf changed")
	}
	// The order of the names does not matter.
	n := names()
	n[0], n[len(n)-1] = n[len(n)-1], n[0]
	if r3, _ := Ensure("kdb", n, r1.State, t0); r3.LeafChanged {
		t.Errorf("the order of the names renews the leaf")
	}
}

func TestLeafIsRenewedWithAThirdOfItsLifeLeft(t *testing.T) {
	r1, _ := Ensure("kdb", names(), State{}, t0)
	before := t0.Add(LeafLife*2/3 - 24*time.Hour)
	if r, _ := Ensure("kdb", names(), r1.State, before); r.LeafChanged {
		t.Errorf("renewed too early")
	}
	after := t0.Add(LeafLife*2/3 + 24*time.Hour)
	r2, err := Ensure("kdb", names(), r1.State, after)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.LeafChanged || r2.CAChanged {
		t.Errorf("%+v: the leaf is due and the CA is not", r2)
	}
	if !bytes.Equal(r2.State.CACertPEM, r1.State.CACertPEM) {
		t.Errorf("the CA changed")
	}
	if err := verify(t, r2.State, "kdb-0.kingres-hl.db.svc", after); err != nil {
		t.Errorf("the renewed leaf: %v", err)
	}
}

func TestNewNamesMakeANewLeafAndKeepTheCA(t *testing.T) {
	r1, _ := Ensure("kdb", names(), State{}, t0)
	more := Names("kdb", "db", "kingres-hl", []string{"db.example.com"})
	r2, err := Ensure("kdb", more, r1.State, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.LeafChanged || r2.CAChanged {
		t.Errorf("%+v", r2)
	}
	if err := verify(t, r2.State, "db.example.com", t0); err != nil {
		t.Errorf("%v", err)
	}
}

func TestCANearItsEndMakesBothAgain(t *testing.T) {
	r1, _ := Ensure("kdb", names(), State{}, t0)
	at := t0.Add(CALife*2/3 + 24*time.Hour)
	r2, err := Ensure("kdb", names(), r1.State, at)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.CAChanged || !r2.LeafChanged {
		t.Errorf("%+v", r2)
	}
	if bytes.Equal(r2.State.CACertPEM, r1.State.CACertPEM) {
		t.Errorf("the CA is the same")
	}
}

func TestDamagedStateIsRepaired(t *testing.T) {
	r1, _ := Ensure("kdb", names(), State{}, t0)
	other, _ := Ensure("kdb", names(), State{}, t0)
	cases := map[string]State{
		"no key":                    {CACertPEM: r1.State.CACertPEM, CAKeyPEM: r1.State.CAKeyPEM, CertPEM: r1.State.CertPEM},
		"garbage leaf":              {CACertPEM: r1.State.CACertPEM, CAKeyPEM: r1.State.CAKeyPEM, CertPEM: []byte("x"), KeyPEM: r1.State.KeyPEM},
		"garbage CA":                {CACertPEM: []byte("x"), CAKeyPEM: r1.State.CAKeyPEM, CertPEM: r1.State.CertPEM, KeyPEM: r1.State.KeyPEM},
		"CA without its key":        {CACertPEM: r1.State.CACertPEM, CertPEM: r1.State.CertPEM, KeyPEM: r1.State.KeyPEM},
		"a leaf of another CA":      {CACertPEM: r1.State.CACertPEM, CAKeyPEM: r1.State.CAKeyPEM, CertPEM: other.State.CertPEM, KeyPEM: other.State.KeyPEM},
		"a leaf that is not a leaf": {CACertPEM: r1.State.CACertPEM, CAKeyPEM: r1.State.CAKeyPEM, CertPEM: r1.State.CACertPEM, KeyPEM: r1.State.CAKeyPEM},
	}
	for name, s := range cases {
		r, err := Ensure("kdb", names(), s, t0)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := verify(t, r.State, "kdb-1.kingres-hl.db.svc", t0); err != nil {
			t.Errorf("%s: not repaired: %v", name, err)
		}
	}
	if _, err := Ensure("kdb", nil, State{}, t0); err == nil {
		t.Errorf("no names accepted")
	}
}
