// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The leader that adds a server signs the request that the new (passive) server prepared. When it refuses a request that names more than it allows, the leader asks the new server again, which
// answers with its server names only; the fake CA here is strict like the real one. Only a 422 is retried, once.

// passiveServer is a server that has not been added yet and asks for the extra names.
func passiveServer(t *testing.T) *cluster.Service {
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
	svc, err := cluster.New(cluster.Config{DataDir: dir, BinDir: bin, ServerHost: "db9", CertificateDNSNames: []string{"kdb-client", "kdb-client.db.svc"}, Logger: slog.New(slog.DiscardHandler)}, node)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func csrNames(t *testing.T, p wire.PrepareResponse) []string {
	t.Helper()
	blk, _ := pem.Decode([]byte(p.CSR))
	csr, err := x509.ParseCertificateRequest(blk.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return csr.DNSNames
}

func TestTheLeaderAsksTheNewServerAgainAfterARefusalForExtraNames(t *testing.T) {
	ca, err := pki.CreateCA(t.TempDir(), "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	oldCA := pki.Names{CommonName: "db9", DNS: []string{"localhost"}, IPs: []net.IP{net.ParseIP("127.0.0.1")}} // allows no further name
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))

	run := func(t *testing.T, srv *cluster.Service, sign func(csr []byte) error) (cert string, err error, prepares, introductions int) {
		t.Helper()
		first, perr := srv.PrepareMemberForLeader("0.4.0", false)
		if perr != nil {
			t.Fatal(perr)
		}
		prepare := func() (wire.PrepareResponse, error) { prepares++; return srv.PrepareMemberForLeader("0.4.0", true) }
		introduce := func(p wire.PrepareResponse) (string, error) {
			introductions++
			if err := sign([]byte(p.CSR)); err != nil {
				return "", err
			}
			crt, _, serr := ca.Sign([]byte(p.CSR), oldCA, time.Now())
			if serr != nil {
				return "", problem.New(problem.Unprocessable, "The certificate request was refused: "+serr.Error())
			}
			return string(crt), nil
		}
		cert, err = introduceWithFallback(log, first, prepare, introduce)
		return
	}
	noop := func([]byte) error { return nil }

	t.Run("a 422 for the extra names: asked again, signed with the server names only", func(t *testing.T) {
		cert, err, prepares, intros := run(t, passiveServer(t), noop)
		if err != nil || prepares != 1 || intros != 2 {
			t.Fatalf("%v prepares %d introductions %d", err, prepares, intros)
		}
		blk, _ := pem.Decode([]byte(cert))
		c, perr := x509.ParseCertificate(blk.Bytes)
		if perr != nil || slices.Contains(c.DNSNames, "kdb-client") || !slices.Contains(c.DNSNames, "db9") {
			t.Fatalf("%v %v", c.DNSNames, perr)
		}
		if !strings.Contains(logs.String(), "asking it again") {
			t.Errorf("no warning: %q", logs.String())
		}
	})
	t.Run("the prepare with the signal answers with the server names only", func(t *testing.T) {
		srv := passiveServer(t)
		first, _ := srv.PrepareMemberForLeader("0.4.0", false)
		second, _ := srv.PrepareMemberForLeader("0.4.0", true)
		if !slices.Contains(csrNames(t, first), "kdb-client") || slices.Contains(csrNames(t, second), "kdb-client") {
			t.Errorf("first %v second %v", csrNames(t, first), csrNames(t, second))
		}
	})
	t.Run("a CA that allows the names is asked once", func(t *testing.T) {
		wide := pki.Names{CommonName: "db9", DNS: []string{"localhost", "kdb-client", "kdb-client.db.svc"}, IPs: []net.IP{net.ParseIP("127.0.0.1")}}
		saved := oldCA
		oldCA = wide
		defer func() { oldCA = saved }()
		cert, err, prepares, intros := run(t, passiveServer(t), noop)
		blk, _ := pem.Decode([]byte(cert))
		if err != nil || prepares != 0 || intros != 1 || blk == nil {
			t.Fatalf("%v prepares %d introductions %d", err, prepares, intros)
		}
	})
	t.Run("an error that is not a 422 is not retried", func(t *testing.T) {
		boom := errors.New("the database is gone")
		_, err, prepares, intros := run(t, passiveServer(t), func([]byte) error { return boom })
		if !errors.Is(err, boom) || prepares != 0 || intros != 1 {
			t.Fatalf("%v prepares %d introductions %d", err, prepares, intros)
		}
		_, err, prepares, intros = run(t, passiveServer(t), func([]byte) error { return problem.New(problem.Conflict, "exists") })
		if err == nil || prepares != 0 || intros != 1 {
			t.Fatalf("a 409: %v prepares %d introductions %d", err, prepares, intros)
		}
	})
	t.Run("a refusal of the request with the server names is returned and not retried again", func(t *testing.T) {
		refuse := func([]byte) error { return problem.New(problem.Unprocessable, "refused for another reason") }
		_, err, prepares, intros := run(t, passiveServer(t), refuse)
		if !cluster.CertificateRefusedProblem(err) || prepares != 1 || intros != 2 {
			t.Fatalf("%v prepares %d introductions %d", err, prepares, intros)
		}
	})
	t.Run("a second prepare that fails or names another server leaves the first refusal", func(t *testing.T) {
		first := wire.PrepareResponse{ServerID: "db9", CSR: "x"}
		refuse := func(wire.PrepareResponse) (string, error) { return "", problem.New(problem.Unprocessable, "no") }
		for _, prep := range []func() (wire.PrepareResponse, error){
			func() (wire.PrepareResponse, error) { return wire.PrepareResponse{}, errors.New("unreachable") },
			func() (wire.PrepareResponse, error) { return wire.PrepareResponse{ServerID: "db8"}, nil },
		} {
			if _, err := introduceWithFallback(log, first, prep, refuse); !cluster.CertificateRefusedProblem(err) {
				t.Errorf("%v", err)
			}
		}
	})
}
