// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package tlsca is the operator's own certificate authority for the REST port
// (design 8.3, mode "operator"): no dependency on cert-manager. It makes a CA
// and one leaf certificate for the cluster, and renews the leaf when it is past
// two thirds of its life or when the names it must carry changed. Standard
// library only.
//
// The CA key never goes into the Secret that the pods mount: the pods get the
// leaf (tls.crt, tls.key) and the public CA (ca.crt), the CA key stays in a
// Secret that only the operator reads.
package tlsca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"time"
)

const (
	// LeafLife is two years; the leaf is renewed with one third of its life left,
	// so that the renewal falls in a planned update (design 8.3).
	LeafLife = 2 * 365 * 24 * time.Hour
	// CALife is ten years.
	CALife = 10 * 365 * 24 * time.Hour
	// RenewFraction is the part of the life that must remain, one third.
	RenewFraction = 3
)

// State is what the operator keeps: the CA (certificate and key) and the leaf.
type State struct {
	CACertPEM, CAKeyPEM []byte
	CertPEM, KeyPEM     []byte
}

// Names returns the DNS names of the leaf for a cluster (design 8.3), sorted
// and without duplicates: localhost (so that kubectl port-forward with the CA
// verifies), every server through the headless Service, the client Service (the address
// that applications connect to), and the console Service.
func Names(cluster, namespace, headless string, extra []string) []string {
	n := []string{
		"localhost",
		fmt.Sprintf("*.%s.%s.svc", headless, namespace),
		fmt.Sprintf("%s.%s.svc", headless, namespace),
		cluster + "-client",
		fmt.Sprintf("%s-client.%s", cluster, namespace),
		fmt.Sprintf("%s-client.%s.svc", cluster, namespace),
		cluster + "-console",
		fmt.Sprintf("%s-console.%s", cluster, namespace),
		fmt.Sprintf("%s-console.%s.svc", cluster, namespace),
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range append(n, extra...) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func newKey() (*ecdsa.PrivateKey, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }

func serial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
}

func pemCert(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func pemKey(k *ecdsa.PrivateKey) ([]byte, error) {
	b, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b}), nil
}

func parseCert(p []byte) (*x509.Certificate, error) {
	b, _ := pem.Decode(p)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("not a PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}

func parseKey(p []byte) (*ecdsa.PrivateKey, error) {
	b, _ := pem.Decode(p)
	if b == nil {
		return nil, errors.New("not a PEM key")
	}
	return x509.ParseECPrivateKey(b.Bytes)
}

func newCA(cluster string, now time.Time) (certPEM, keyPEM []byte, err error) {
	k, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	sn, err := serial()
	if err != nil {
		return nil, nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{CommonName: "KingresDB REST CA " + cluster, Organization: []string{"KingresDB operator"}},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(CALife),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return nil, nil, err
	}
	kp, err := pemKey(k)
	return pemCert(der), kp, err
}

func newLeaf(ca *x509.Certificate, caKey *ecdsa.PrivateKey, names []string, now time.Time) (certPEM, keyPEM []byte, err error) {
	k, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	sn, err := serial()
	if err != nil {
		return nil, nil, err
	}
	notAfter := now.Add(LeafLife)
	if notAfter.After(ca.NotAfter) {
		notAfter = ca.NotAfter
	}
	tpl := &x509.Certificate{
		SerialNumber: sn,
		Subject:      pkix.Name{CommonName: names[0]},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     names,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &k.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}
	kp, err := pemKey(k)
	return pemCert(der), kp, err
}

// Result says what Ensure did.
type Result struct {
	State       State
	CAChanged   bool
	LeafChanged bool
	// NotAfter is the end of the leaf's validity.
	NotAfter time.Time
}

// Ensure makes what is missing or due: the CA when there is none or when it has
// less than a third of its life left (then the leaf is made again too), and the
// leaf when it is missing, does not carry exactly the names, is not signed by
// this CA, or has less than a third of its life left. A State that is complete
// and fresh comes back unchanged, so a pass of the controller that finds
// nothing to do writes nothing.
func Ensure(cluster string, names []string, cur State, now time.Time) (Result, error) {
	if len(names) == 0 {
		return Result{}, errors.New("no names")
	}
	names = append([]string(nil), names...)
	sort.Strings(names)
	res := Result{State: cur}

	var ca *x509.Certificate
	var caKey *ecdsa.PrivateKey
	if len(cur.CACertPEM) > 0 && len(cur.CAKeyPEM) > 0 {
		c, err1 := parseCert(cur.CACertPEM)
		k, err2 := parseKey(cur.CAKeyPEM)
		if err1 == nil && err2 == nil && c.IsCA && !due(c, now) {
			ca, caKey = c, k
		}
	}
	if ca == nil {
		cp, kp, err := newCA(cluster, now)
		if err != nil {
			return Result{}, err
		}
		res.State.CACertPEM, res.State.CAKeyPEM = cp, kp
		res.CAChanged = true
		ca, _ = parseCert(cp)
		caKey, _ = parseKey(kp)
	}

	needLeaf := res.CAChanged || len(cur.CertPEM) == 0 || len(cur.KeyPEM) == 0
	if !needLeaf {
		leaf, err := parseCert(cur.CertPEM)
		if err != nil || !sameNames(leaf.DNSNames, names) || due(leaf, now) {
			needLeaf = true
		} else {
			pool := x509.NewCertPool()
			pool.AddCert(ca)
			if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
				needLeaf = true
			} else if _, err := parseKey(cur.KeyPEM); err != nil {
				needLeaf = true
			}
		}
	}
	if needLeaf {
		cp, kp, err := newLeaf(ca, caKey, names, now)
		if err != nil {
			return Result{}, err
		}
		res.State.CertPEM, res.State.KeyPEM = cp, kp
		res.LeafChanged = true
	}
	leaf, err := parseCert(res.State.CertPEM)
	if err != nil {
		return Result{}, err
	}
	res.NotAfter = leaf.NotAfter
	return res, nil
}

// due reports whether less than a third of the life of c is left.
func due(c *x509.Certificate, now time.Time) bool {
	life := c.NotAfter.Sub(c.NotBefore)
	return c.NotAfter.Sub(now) < life/RenewFraction
}

func sameNames(a, b []string) bool {
	a = append([]string(nil), a...)
	sort.Strings(a)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
