// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"net"
	"slices"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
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
