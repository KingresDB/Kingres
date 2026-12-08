// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The PostgreSQL certificate that the CA signs carries the names of the client Service besides the server id, so that sslmode=verify-full works through the Service; and without the setting nothing changes.
func TestSignedCertificateNamesTheClientService(t *testing.T) {
	svc := newFingerprintService(t, setup.Uninitialized)
	svc.cfg.ServerHost = "db1"
	svc.cfg.CertificateDNSNames = []string{"kdb-client", "kdb-client.db", "kdb-client.db.svc", "kdb-client.db.svc.cluster.local", "db1"}
	ca, err := pki.CreateCA(t.TempDir(), "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ips := []net.IP{net.ParseIP("127.0.0.1")}
	_, csr, err := pki.NewKeyAndCSR(svc.RequestNames()) // the server asks for the names; the CA allows them
	if err != nil {
		t.Fatal(err)
	}
	crt, _, err := ca.Sign(csr, svc.CertificateNames("db1", ips), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := pki.ParseCertPEM(crt)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"db1", "localhost", "kdb-client", "kdb-client.db", "kdb-client.db.svc", "kdb-client.db.svc.cluster.local"} {
		if !slices.Contains(cert.DNSNames, want) {
			t.Errorf("the certificate lacks %q: %v", want, cert.DNSNames)
		}
	}
	if err := cert.VerifyHostname("kdb-client.db.svc"); err != nil {
		t.Errorf("verify-full against the Service name: %v", err)
	}
	if n := len(slices.DeleteFunc(slices.Clone(cert.DNSNames), func(s string) bool { return s != "db1" })); n != 1 {
		t.Errorf("the server id is named %d times: %v", n, cert.DNSNames)
	}

	svc.cfg.CertificateDNSNames = nil
	if got := svc.CertificateNames("db1", ips).DNS; !slices.Equal(got, []string{"localhost"}) {
		t.Errorf("without the setting the names are %v", got)
	}
}

// A request that names something the CA does not allow is refused: the names are what the signer vouches for.
func TestCertificateRequestWithAnUnallowedServiceNameIsRefused(t *testing.T) {
	svc := newFingerprintService(t, setup.Uninitialized)
	svc.cfg.ServerHost = "db1"
	svc.cfg.CertificateDNSNames = []string{"kdb-client"}
	ca, err := pki.CreateCA(t.TempDir(), "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, csr, err := pki.NewKeyAndCSR(svc.RequestNames())
	if err != nil {
		t.Fatal(err)
	}
	ips := []net.IP{net.ParseIP("127.0.0.1")}
	if _, _, err := ca.Sign(csr, pki.Names{CommonName: "db1", DNS: []string{"localhost"}, IPs: ips}, time.Now()); err == nil {
		t.Fatal("a name that the signer does not vouch for was signed")
	}
}

// Mixed versions: a CA of an older version (or with another certificate-dns-names) refuses the request that names the client Service. The requester asks once more with its own names,
// logs a warning, and gets a certificate without the further names; the CA stays strict.
func TestACertificateRefusedForFurtherNamesIsAskedAgainWithTheBaseNames(t *testing.T) {
	svc := newFingerprintService(t, setup.Uninitialized)
	svc.cfg.ServerHost = "db1"
	svc.cfg.CertificateDNSNames = []string{"kdb-client", "kdb-client.db.svc"}
	var logs bytes.Buffer
	svc.log = slog.New(slog.NewTextHandler(&logs, nil))
	ca, err := pki.CreateCA(t.TempDir(), "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ips := []net.IP{net.ParseIP("127.0.0.1")}
	oldCA := pki.Names{CommonName: "db1", DNS: []string{"localhost"}, IPs: ips} // allows no further name
	var issued []byte
	calls := 0
	ask := func(base bool) error {
		calls++
		_, csr, err := pki.NewKeyAndCSR(svc.RequestNames())
		if base {
			_, csr, err = pki.NewKeyAndCSR(svc.ServerNames())
		}
		if err != nil {
			return err
		}
		crt, _, err := ca.Sign(csr, oldCA, time.Now())
		if err != nil {
			return &peerclient.APIError{Status: 422, Code: "unprocessable", Message: err.Error()}
		}
		issued = crt
		return nil
	}
	if err := svc.AskWithNameFallback(ask); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("%d asks, want the full request and one base request", calls)
	}
	cert, err := pki.ParseCertPEM(issued)
	if err != nil || slices.Contains(cert.DNSNames, "kdb-client") {
		t.Fatalf("%v %v", cert.DNSNames, err)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "was refused; retrying with the server names only") {
		t.Errorf("no warning: %q", logs.String())
	}
	// the next renewal asks for the full set again
	calls = 0
	_ = svc.AskWithNameFallback(ask)
	if calls != 2 {
		t.Errorf("the second renewal did not start with the full set: %d asks", calls)
	}
	// a refusal of the base request, or any other error, is returned and not repeated
	other := errors.New("the leader is not reachable")
	calls = 0
	if err := svc.AskWithNameFallback(func(bool) error { calls++; return other }); err != other || calls != 1 {
		t.Errorf("%v %d", err, calls)
	}
	calls = 0
	if err := svc.AskWithNameFallback(func(bool) error { calls++; return &peerclient.APIError{Status: 422} }); !CertificateRefused(err) || calls != 2 {
		t.Errorf("%v %d", err, calls)
	}
	// a server that asked for no further names is not asked twice
	svc.cfg.CertificateDNSNames = nil
	calls = 0
	_ = svc.AskWithNameFallback(func(bool) error { calls++; return &peerclient.APIError{Status: 422} })
	if calls != 1 {
		t.Errorf("%d asks without further names", calls)
	}
}

// A leader that adds this server may refuse the request with the extra names (an older CA): this server is passive, so the leader says so explicitly in its second ask. Nothing is remembered:
// an add that was aborted leaves no trace and the next add gets the full names.
func TestOnlyTheExplicitSignalOfTheLeaderMakesTheServerAnswerWithServerNamesOnly(t *testing.T) {
	svc := newFingerprintService(t, setup.Uninitialized)
	svc.cfg.ServerHost = "db1"
	svc.cfg.CertificateDNSNames = []string{"kdb-client"}
	var logs bytes.Buffer
	svc.log = slog.New(slog.NewTextHandler(&logs, nil))
	dnsOf := func(r wire.PrepareResponse) []string {
		blk, _ := pem.Decode([]byte(r.CSR))
		csr, err := x509.ParseCertificateRequest(blk.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return csr.DNSNames
	}
	// an aborted add: the leader asked, got the full set, and never came back
	for i := 0; i < 3; i++ {
		r, err := svc.PrepareMemberForLeader("0.4.0", false)
		if err != nil || !slices.Contains(dnsOf(r), "kdb-client") {
			t.Fatalf("ask %d without the signal: %v %v", i, dnsOf(r), err)
		}
	}
	if strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("a warning without the signal: %q", logs.String())
	}
	// the explicit signal
	r, err := svc.PrepareMemberForLeader("0.4.0", true)
	if err != nil || slices.Contains(dnsOf(r), "kdb-client") || !slices.Contains(dnsOf(r), "db1") {
		t.Fatalf("with the signal: %v %v", dnsOf(r), err)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("no warning: %q", logs.String())
	}
	// and the next normal add asks for the full set again
	if r, _ := svc.PrepareMemberForLeader("0.4.0", false); !slices.Contains(dnsOf(r), "kdb-client") {
		t.Errorf("after the retry: %v", dnsOf(r))
	}
	// a server without further names has nothing to drop
	svc.cfg.CertificateDNSNames = nil
	if r, _ := svc.PrepareMemberForLeader("0.4.0", true); slices.Contains(dnsOf(r), "kdb-client") {
		t.Error("names from nowhere")
	}
	if !CertificateRefusedProblem(problem.New(problem.Unprocessable, "x")) || CertificateRefusedProblem(errors.New("x")) {
		t.Error("CertificateRefusedProblem")
	}
}
