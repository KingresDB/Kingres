// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package certreload

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// pair makes a self-signed certificate for the name and returns the PEM files.
func pair(t *testing.T, name string) (certPEM, keyPEM []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{name}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(k)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
}

func write(t *testing.T, dir, name string, b []byte, mod time.Time) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
	return p
}

func cn(t *testing.T, c *tls.Certificate) string {
	t.Helper()
	x, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return x.Subject.CommonName
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func setup(t *testing.T) (r *Reloader, dir string, ck *clock, reloads *[]error) {
	t.Helper()
	dir = t.TempDir()
	cp, kp := pair(t, "first.example")
	base := time.Now().Add(-time.Hour)
	cf, kf := write(t, dir, "tls.crt", cp, base), write(t, dir, "tls.key", kp, base)
	r, err := New(cf, kf)
	if err != nil {
		t.Fatal(err)
	}
	ck = &clock{time.Now()}
	r.now = ck.now
	r.checked = ck.t
	var got []error
	r.OnReload = func(err error) { got = append(got, err) }
	return r, dir, ck, &got
}

func TestLoadsAtStartAndRefusesAnInvalidPair(t *testing.T) {
	dir := t.TempDir()
	if _, err := New(filepath.Join(dir, "no.crt"), filepath.Join(dir, "no.key")); err == nil {
		t.Errorf("missing files accepted")
	}
	cp, _ := pair(t, "a")
	_, kp := pair(t, "b")
	cf, kf := write(t, dir, "c", cp, time.Now()), write(t, dir, "k", kp, time.Now())
	if _, err := New(cf, kf); err == nil {
		t.Errorf("a certificate and a key that do not match were accepted")
	}
}

func TestReloadsAChangedCertificateWithoutARestart(t *testing.T) {
	r, dir, ck, reloads := setup(t)
	c, _ := r.GetCertificate(nil)
	if cn(t, c) != "first.example" {
		t.Fatalf("%s", cn(t, c))
	}
	// A renewal is written; before the interval nothing is read.
	cp, kp := pair(t, "second.example")
	now := time.Now()
	write(t, dir, "tls.crt", cp, now)
	write(t, dir, "tls.key", kp, now)
	ck.t = ck.t.Add(10 * time.Second)
	if c, _ := r.GetCertificate(nil); cn(t, c) != "first.example" {
		t.Errorf("the files were read before the interval")
	}
	ck.t = ck.t.Add(DefaultInterval)
	if c, _ := r.GetCertificate(nil); cn(t, c) != "second.example" {
		t.Errorf("the renewed certificate was not served: %s", cn(t, c))
	}
	if len(*reloads) != 1 || (*reloads)[0] != nil {
		t.Errorf("reloads %v", *reloads)
	}
	// Nothing changed: nothing is read, nothing is reported.
	ck.t = ck.t.Add(2 * DefaultInterval)
	r.GetCertificate(nil)
	if len(*reloads) != 1 {
		t.Errorf("a pass without a change reported %v", *reloads)
	}
}

func TestAPairThatDoesNotLoadIsNotUsedAndIsNotReadAgain(t *testing.T) {
	r, dir, ck, reloads := setup(t)
	// A half-written renewal: a new certificate with the old key.
	cp, _ := pair(t, "third.example")
	write(t, dir, "tls.crt", cp, time.Now())
	ck.t = ck.t.Add(2 * DefaultInterval)
	c, _ := r.GetCertificate(nil)
	if cn(t, c) != "first.example" {
		t.Errorf("a pair that does not match was served: %s", cn(t, c))
	}
	if len(*reloads) != 1 || (*reloads)[0] == nil {
		t.Fatalf("reloads %v", *reloads)
	}
	ck.t = ck.t.Add(2 * DefaultInterval)
	r.GetCertificate(nil)
	if len(*reloads) != 1 {
		t.Errorf("the same broken pair was reported again: %v", *reloads)
	}
	// The key arrives: the pair is good now and is served.
	cp2, kp2 := pair(t, "fourth.example")
	write(t, dir, "tls.crt", cp2, time.Now().Add(time.Minute))
	write(t, dir, "tls.key", kp2, time.Now().Add(time.Minute))
	ck.t = ck.t.Add(2 * DefaultInterval)
	if c, _ := r.GetCertificate(nil); cn(t, c) != "fourth.example" {
		t.Errorf("the repaired pair is not served: %s", cn(t, c))
	}
}

func TestAMissingFileKeepsTheCertificate(t *testing.T) {
	r, dir, ck, reloads := setup(t)
	if err := os.Remove(filepath.Join(dir, "tls.key")); err != nil {
		t.Fatal(err)
	}
	ck.t = ck.t.Add(2 * DefaultInterval)
	if c, err := r.GetCertificate(nil); err != nil || cn(t, c) != "first.example" {
		t.Errorf("%v", err)
	}
	if len(*reloads) != 0 {
		t.Errorf("a Secret that is being replaced was reported: %v", *reloads)
	}
}

// End to end: a TLS server that serves the Reloader gives a client the new
// certificate on a new connection, with no restart of the server.
func TestAServerServesTheRenewedCertificateOnNewConnections(t *testing.T) {
	r, dir, ck, _ := setup(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}), TLSConfig: r.Config()}
	go srv.ServeTLS(ln, "", "") //nolint:errcheck // ends with the test
	defer srv.Close()
	seen := func() string {
		conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // reads the certificate only
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0].Subject.CommonName
	}
	if seen() != "first.example" {
		t.Fatalf("first")
	}
	cp, kp := pair(t, "second.example")
	write(t, dir, "tls.crt", cp, time.Now())
	write(t, dir, "tls.key", kp, time.Now())
	ck.t = ck.t.Add(2 * DefaultInterval)
	if got := seen(); got != "second.example" {
		t.Errorf("the server serves %s", got)
	}
	_ = httptest.NewRecorder
}
