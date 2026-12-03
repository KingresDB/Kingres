// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradetest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// FakeGitHub is a stand-in for the API and the downloads of GitHub for one release: an HTTPS server on a loopback address whose certificate is signed by a certificate authority of
// its own (CAFile holds it). The kingresd of the build of the cluster tests reaches it through KINGRES_TEST_GITHUB_API and KINGRES_TEST_GITHUB_CA; no other build does.
type FakeGitHub struct {
	URL    string // https://127.0.0.1:<port>
	CAFile string
	srv    *http.Server
	mu     sync.Mutex
	// Requests records the paths asked for, in order.
	reqs []string
	// Fail, when set, answers the downloads with this status (a rate limit or an outage).
	fail int
}

// NewFakeGitHub starts the server for the release r, with its files in dir. Stop it with Close.
func NewFakeGitHub(dir string, r *Release) (*FakeGitHub, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kingres test authority"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	leafTmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	g := &FakeGitHub{CAFile: filepath.Join(dir, "ca.pem")}
	if err := os.WriteFile(g.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		return nil, err
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}})
	if err != nil {
		return nil, err
	}
	g.URL = "https://" + ln.Addr().String()
	tag := fmt.Sprintf("kingres-%s-pg%d", r.Spec.Version, r.Spec.Major)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, q *http.Request) {
		g.mu.Lock()
		g.reqs = append(g.reqs, q.URL.Path)
		fail := g.fail
		g.mu.Unlock()
		switch {
		case q.URL.Path == "/repos/KingresDB/Kingres/releases":
			var assets []map[string]any
			for _, n := range r.Names() {
				assets = append(assets, map[string]any{"name": n, "size": len(r.Files[n]), "browser_download_url": g.URL + "/dl/" + n})
			}
			w.Header().Set("ETag", `"fake-1"`)
			_ = json.NewEncoder(w).Encode([]map[string]any{{"tag_name": tag, "draft": false, "prerelease": false, "body": "synthetic release " + r.Spec.Version,
				"published_at": time.Now().UTC().Format(time.RFC3339), "assets": assets}})
		case strings.HasPrefix(q.URL.Path, "/dl/"):
			if fail != 0 {
				w.WriteHeader(fail)
				return
			}
			b, ok := r.Files[strings.TrimPrefix(q.URL.Path, "/dl/")]
			if !ok {
				w.WriteHeader(404)
				return
			}
			_, _ = w.Write(b)
		default:
			w.WriteHeader(404)
		}
	})
	g.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = g.srv.Serve(ln) }()
	return g, nil
}

// SetFail makes the downloads answer with the status (0 makes them work again).
func (g *FakeGitHub) SetFail(status int) { g.mu.Lock(); g.fail = status; g.mu.Unlock() }

// Requests returns the paths that were asked for.
func (g *FakeGitHub) Requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.reqs...)
}

// Close stops the server.
func (g *FakeGitHub) Close() { _ = g.srv.Close() }
