// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// startSourcePG is the source of an incoming transfer: the build under test, or, when KINGRES_P24_SOURCE_IMAGE names an official image (postgres:15, 16 or 17),
// that image in a container (initdb with the locale C.UTF-8: the cluster makes the private database with the locale of the source, so a source whose locale the servers lack is refused) (memory capped, its own name, removed at the end). Both present a TLS certificate for 127.0.0.1 and have wal_level logical.
func startSourcePG(t *testing.T, root string, clusterCA []byte, nodeCert, nodeKey string) *externalPG {
	img := os.Getenv("KINGRES_P24_SOURCE_IMAGE")
	if img == "" {
		return startExternalPG(t, root, clusterCA, nodeCert, nodeKey)
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker")
	}
	if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
		t.Skipf("image %s is not pulled", img)
	}
	e := &externalPG{t: t, dir: filepath.Join(root, "ext"), port: pgtest.FreePort(t), password: "pw24"}
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(78), Subject: pkix.Name{CommonName: "external"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	e.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	certs := filepath.Join(e.dir, "certs")
	if err := os.MkdirAll(certs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(certs, "server.crt"), e.caPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(certs, "server.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o644); err != nil {
		t.Fatal(err)
	}
	e.container = "p24in2-src-" + strconv.Itoa(e.port)
	_ = exec.Command("docker", "rm", "-f", e.container).Run()
	// the key must belong to the postgres user with mode 0600: copy it in the container before the server starts
	boot := "mkdir -p /ssl && cp /certs/server.crt /certs/server.key /ssl/ && chown postgres:postgres /ssl/* && chmod 600 /ssl/server.key && exec docker-entrypoint.sh postgres " +
		"-c ssl=on -c ssl_cert_file=/ssl/server.crt -c ssl_key_file=/ssl/server.key -c wal_level=logical -c max_wal_senders=16 -c max_replication_slots=16 -c password_encryption=scram-sha-256"
	out, err := exec.Command("docker", "run", "-d", "--name", e.container, "--memory", "1g", "-e", "POSTGRES_PASSWORD="+e.password, "-e", "POSTGRES_INITDB_ARGS=--locale=C.UTF-8 -E UTF8", "-p", fmt.Sprintf("127.0.0.1:%d:5432", e.port),
		"-v", certs+":/certs:ro", "--entrypoint", "bash", img, "-c", boot).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v: %s", err, out)
	}
	e.running = true
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", e.container).Run() })
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		if exec.Command("docker", "exec", e.container, "pg_isready", "-U", "postgres", "-h", "127.0.0.1").Run() == nil {
			// the entrypoint starts a temporary server first; the real one is up when SSL answers on the mapped port
			time.Sleep(3 * time.Second)
			if exec.Command("docker", "exec", e.container, "pg_isready", "-U", "postgres", "-h", "127.0.0.1").Run() == nil {
				return e
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("the source container did not become ready\n%s", e.log())
	return nil
}
