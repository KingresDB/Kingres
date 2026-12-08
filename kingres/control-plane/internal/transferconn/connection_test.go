// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"
)

// testCert makes a self-signed certificate and its private key, both as PEM.
func testCert(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd})
}

func good() Input {
	return Input{Name: "orders-src", Purpose: PurposeSource, Host: "db.example.org", Port: 5432, Database: "orders", User: "kingres", SSLMode: SSLVerifyFull,
		Secrets: Secrets{SecretPassword: []byte("s3cret-pass")}}
}

func fields(errs []string) string { return strings.Join(errs, ",") }

func fieldsOf(in Input, create bool) string {
	var out []string
	for _, e := range in.Validate(create) {
		out = append(out, e.Field)
	}
	return fields(out)
}

func TestValidateAGoodConnection(t *testing.T) {
	if got := fieldsOf(good(), true); got != "" {
		t.Errorf("a good connection: %s", got)
	}
	in := good()
	in.Host, in.Purpose, in.SingleUse = "2001:db8::5", PurposeTarget, true
	if got := fieldsOf(in, true); got != "" {
		t.Errorf("an IPv6 literal and a single-use target: %s", got)
	}
}

func TestValidateRefusesWhatIsNotAConnection(t *testing.T) {
	cert, key := testCert(t)
	cases := map[string]func(*Input){
		"/name":              func(i *Input) { i.Name = "Has Space" },
		"/purpose":           func(i *Input) { i.Purpose = "both" },
		"/host":              func(i *Input) { i.Host = "bad host/path" },
		"/port":              func(i *Input) { i.Port = 70000 },
		"/databaseName":      func(i *Input) { i.Database = "" },
		"/userName":          func(i *Input) { i.User = strings.Repeat("u", 64) },
		"/sslmode":           func(i *Input) { i.SSLMode = "require" },
		"/password":          func(i *Input) { i.Secrets = Secrets{} },
		"/rootCertificate":   func(i *Input) { i.Secrets[SecretRootCertificate] = []byte("not pem") },
		"/clientCertificate": func(i *Input) { i.Secrets[SecretClientCertificate] = cert },
		"/clientKey": func(i *Input) {
			i.Secrets[SecretClientCertificate] = cert
			i.Secrets[SecretClientKey] = cert // a certificate where a key belongs
		},
		"/unknown": func(i *Input) { i.Secrets["unknown"] = []byte("x") },
	}
	for want, mutate := range cases {
		in := good()
		in.Secrets = Secrets{SecretPassword: []byte("pw")}
		mutate(&in)
		if got := fieldsOf(in, true); !strings.Contains(got, want) {
			t.Errorf("%s not reported: %q", want, got)
		}
	}
	// No mode below verify-ca is ever offered.
	for _, m := range []string{"disable", "allow", "prefer", "require", ""} {
		in := good()
		in.SSLMode = m
		if got := fieldsOf(in, true); !strings.Contains(got, "/sslmode") {
			t.Errorf("sslmode %q accepted", m)
		}
	}
	// A client certificate with its key replaces the password; a key alone does not.
	in := good()
	in.Secrets = Secrets{SecretClientCertificate: cert, SecretClientKey: key}
	if got := fieldsOf(in, true); got != "" {
		t.Errorf("certificate login: %s", got)
	}
	in.Secrets = Secrets{SecretClientKey: key}
	if got := fieldsOf(in, true); got == "" {
		t.Error("a key without its certificate was accepted")
	}
	// An encrypted key is refused, not decrypted.
	enc, err := x509.EncryptPEMBlock(rand.Reader, "PRIVATE KEY", []byte("k"), []byte("p"), x509.PEMCipherAES256) //nolint:staticcheck
	if err != nil {
		t.Fatal(err)
	}
	in.Secrets = Secrets{SecretClientCertificate: cert, SecretClientKey: pem.EncodeToMemory(enc)}
	if got := fieldsOf(in, true); !strings.Contains(got, "/clientKey") {
		t.Errorf("an encrypted key: %q", got)
	}
}

func TestAnUpdateChecksOnlyWhatItGives(t *testing.T) {
	if got := fieldsOf(Input{Port: 6432}, false); got != "" {
		t.Errorf("a new port alone: %s", got)
	}
	if got := fieldsOf(Input{Port: 99999}, false); got != "/port" {
		t.Errorf("a bad new port: %q", got)
	}
	if got := fieldsOf(Input{Secrets: Secrets{SecretPassword: []byte("new")}}, false); got != "" {
		t.Errorf("a new password alone: %s", got)
	}
}

// A secret never prints: not with any verb of fmt, not as JSON, and a text that carries one is redacted whole, with a PEM value line by line.
func TestSecretsNeverPrint(t *testing.T) {
	cert, key := testCert(t)
	s := Secrets{SecretPassword: []byte("hunter2-hunter2"), SecretClientKey: key, SecretClientCertificate: cert}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		if out := fmt.Sprintf(verb, s); out != Redacted || strings.Contains(out, "hunter2") {
			t.Errorf("%s printed %q", verb, out)
		}
	}
	type holder struct{ S Secrets }
	if out := fmt.Sprintf("%+v", holder{s}); strings.Contains(out, "hunter2") || strings.Contains(out, "BEGIN") {
		t.Errorf("a struct that holds secrets printed %q", out)
	}
	j, err := json.Marshal(holder{s})
	if err != nil || strings.Contains(string(j), "hunter2") || !strings.Contains(string(j), Redacted) {
		t.Errorf("json: %s %v", j, err)
	}
	line := strings.Split(strings.TrimSpace(string(key)), "\n")[1]
	text := "connection failed: password authentication failed for user x (password hunter2-hunter2); key line " + line + " rejected"
	got := s.Redact(text)
	if strings.Contains(got, "hunter2") || strings.Contains(got, line) {
		t.Errorf("not redacted: %q", got)
	}
	if !strings.Contains(got, "connection failed") {
		t.Errorf("the redaction ate the message: %q", got)
	}
	if got := (Secrets{}).Redact("nothing to hide"); got != "nothing to hide" {
		t.Errorf("%q", got)
	}
}

func TestRootDigestPinsTheCertificates(t *testing.T) {
	a, _ := testCert(t)
	b, _ := testCert(t)
	da, db := RootDigest(a), RootDigest(b)
	if len(da) != 64 || da == db || da != RootDigest(a) {
		t.Errorf("digests %q %q", da, db)
	}
	if RootDigest(nil) != "" || RootDigest([]byte("x")) != "" {
		t.Error("no certificate, no digest")
	}
	if RootDigest(append(append([]byte{}, a...), b...)) == da {
		t.Error("a bundle has its own digest")
	}
}

// An encrypted key in the PKCS#8 form is refused as the other encrypted forms are; the curve block that openssl writes before an EC key is
// not a second key.
func TestKeyFormsThatAreAndAreNotAccepted(t *testing.T) {
	cert, key := testCert(t)
	in := good()
	in.Secrets = Secrets{SecretClientCertificate: cert, SecretClientKey: pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: []byte("x")})}
	if got := fieldsOf(in, true); !strings.Contains(got, "/clientKey") {
		t.Errorf("an encrypted PKCS#8 key: %q", got)
	}
	params := pem.EncodeToMemory(&pem.Block{Type: "EC PARAMETERS", Bytes: []byte{6, 8, 42, 134, 72, 206, 61, 3, 1, 7}})
	in.Secrets = Secrets{SecretClientCertificate: cert, SecretClientKey: append(params, key...)}
	if got := fieldsOf(in, true); got != "" {
		t.Errorf("an EC key with its parameters: %q", got)
	}
	in.Secrets = Secrets{SecretClientCertificate: cert, SecretClientKey: params}
	if got := fieldsOf(in, true); !strings.Contains(got, "/clientKey") {
		t.Errorf("parameters alone are not a key: %q", got)
	}
}
