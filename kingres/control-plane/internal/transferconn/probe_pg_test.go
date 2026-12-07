// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// tlsAuthority makes a CA and a server certificate for 127.0.0.1 and localhost, and returns the paths of the server's files and the CA as PEM.
func tlsAuthority(t *testing.T, dir string) (certFile, keyFile string, caPEM []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	srvKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	// The certificate names 127.0.0.1 only: a connection by the name localhost reaches the same server and must fail verify-full.
	srvTpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "pg"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTpl, ca, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalPKCS8PrivateKey(srvKey)
	certFile, keyFile = filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

// The test of a connection against a real server with TLS: each check names the first thing that fails, and nothing of the server's own
// text is in the result.
func TestProbeAgainstARealServer(t *testing.T) {
	hba := []instance.HBARule{{Type: "hostssl", Databases: []string{"all"}, Users: []string{"all"}, Address: "127.0.0.0/8", Method: "scram-sha-256"}}
	in := pgtest.Start(t, hba)
	ctx := context.Background()
	certFile, keyFile, ca := tlsAuthority(t, t.TempDir())
	admin := in.Connect(t, "postgres")
	for _, q := range []string{
		"ALTER SYSTEM SET ssl = on", fmt.Sprintf("ALTER SYSTEM SET ssl_cert_file = '%s'", certFile), fmt.Sprintf("ALTER SYSTEM SET ssl_key_file = '%s'", keyFile),
		"ALTER SYSTEM SET wal_level = logical",
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := in.Manager.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := in.Manager.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
	admin = in.Connect(t, "postgres")
	for _, q := range []string{
		"CREATE ROLE p_src LOGIN REPLICATION PASSWORD 'src-pass'", "CREATE ROLE p_plain LOGIN PASSWORD 'plain-pass'",
		"CREATE ROLE p_tgt LOGIN PASSWORD 'tgt-pass'", "ALTER ROLE p_tgt SET log_statement = 'all'", "GRANT pg_create_subscription TO p_tgt", "GRANT CREATE ON DATABASE postgres TO p_tgt",
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// A guard that lets the test reach its own loopback and nothing else.
	g := &Guard{LocalAddrs: func() ([]netip.Addr, error) { return nil, nil }, allow: func(a netip.Addr) bool { return a.IsLoopback() }}
	conn := func(purpose, user, mode, host string) Connection {
		return Connection{Purpose: purpose, Host: host, Port: in.Port, Database: "postgres", User: user, SSLMode: mode}
	}
	sec := func(pw string, withCA bool) Secrets {
		s := Secrets{SecretPassword: []byte(pw)}
		if withCA {
			s[SecretRootCertificate] = ca
		}
		return s
	}
	probe := func(c Connection, s Secrets) ProbeResult { return g.Probe(ctx, c, s, 10*time.Second) }
	last := func(r ProbeResult) string {
		if len(r.Checks) == 0 {
			return ""
		}
		l := r.Checks[len(r.Checks)-1]
		return fmt.Sprintf("%s=%v", l.Name, l.OK)
	}
	type tc struct {
		name string
		c    Connection
		s    Secrets
		code string
		end  string
	}
	for _, c := range []tc{
		{"source with every right", conn(PurposeSource, "p_src", SSLVerifyFull, "127.0.0.1"), sec("src-pass", true), CodeOK, "role=true"},
		{"target with the right to subscribe", conn(PurposeTarget, "p_tgt", SSLVerifyFull, "127.0.0.1"), sec("tgt-pass", true), CodeOK, "role=true"},
		{"verify-ca ignores the name", conn(PurposeSource, "p_src", SSLVerifyCA, "localhost"), sec("src-pass", true), CodeOK, "role=true"},
		{"verify-full checks the name", conn(PurposeSource, "p_src", SSLVerifyFull, "localhost"), sec("src-pass", true), CodeTLSFailed, "tls=false"},
		{"no pinned root: the system roots do not know the CA", conn(PurposeSource, "p_src", SSLVerifyFull, "127.0.0.1"), sec("src-pass", false), CodeTLSFailed, "tls=false"},
		{"verify-ca with another CA", conn(PurposeSource, "p_src", SSLVerifyCA, "127.0.0.1"), Secrets{SecretPassword: []byte("src-pass"), SecretRootCertificate: otherCA(t)}, CodeTLSFailed, "tls=false"},
		{"wrong password", conn(PurposeSource, "p_src", SSLVerifyFull, "127.0.0.1"), sec("nope", true), CodeAuthFailed, "login=false"},
		{"no such database", func() Connection {
			c := conn(PurposeSource, "p_src", SSLVerifyFull, "127.0.0.1")
			c.Database = "nowhere"
			return c
		}(), sec("src-pass", true), CodeNoDatabase, "database=false"},
		{"source role without REPLICATION", conn(PurposeSource, "p_plain", SSLVerifyFull, "127.0.0.1"), sec("plain-pass", true), CodeRoleLacks, "role=false"},
		{"target role that may not subscribe", conn(PurposeTarget, "p_plain", SSLVerifyFull, "127.0.0.1"), sec("plain-pass", true), CodeRoleLacks, "role=false"},
	} {
		r := probe(c.c, c.s)
		if r.Code != c.code || last(r) != c.end {
			t.Errorf("%s: code %q (want %q), last check %s (want %s), checks %+v", c.name, r.Code, c.code, last(r), c.end, r.Checks)
		}
		if c.code == CodeOK && (r.Version < 180000 || len(r.Checks) < 7) {
			t.Errorf("%s: version %d, %d checks", c.name, r.Version, len(r.Checks))
		}
		if c.code == CodeOK && c.c.Purpose == PurposeTarget {
			// what the target's own settings would do with a statement is read (here the setting of the role; the managed instance already sets the others to panic)
			if r.Superuser || !strings.Contains(strings.Join(r.Logging, ","), "log_statement=all") {
				t.Errorf("%s: superuser %v, logging %v", c.name, r.Superuser, r.Logging)
			}
		}
	}
	// The adapter of the target: the statement with the password runs on a connection of its own that is closed before the call returns, the session is another
	// connection, and an error is a code and nothing of the text of the server.
	tgt := &Target{Guard: g, Conn: conn(PurposeTarget, "p_tgt", SSLVerifyFull, "127.0.0.1"), Secrets: sec("tgt-pass", true), Timeout: 10 * time.Second}
	defer tgt.Close(ctx)
	if err := tgt.ExecSecret(ctx, []livetransfer.Stmt{{SQL: "SET application_name = 'x-secret-session'"}}, livetransfer.Stmt{SQL: "SELECT 1"}); err != nil {
		t.Fatalf("ExecSecret: %v", err)
	}
	if app, err := tgt.QueryText(ctx, livetransfer.Stmt{SQL: "SHOW application_name"}); err != nil || app != "kingres-transfer" {
		t.Errorf("the settings of the secret statement reached the session: %q %v", app, err)
	}
	for i := 0; ; i++ {
		var n int
		if err := admin.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE application_name IN ('kingres-transfer-secret', 'x-secret-session')").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if i > 40 {
			t.Fatalf("%d connections of the secret statement are still open after the call", n)
		}
		time.Sleep(100 * time.Millisecond)
	}
	err := tgt.ExecSecret(ctx, nil, livetransfer.Stmt{SQL: `SELECT * FROM "table-topsecret-leak"`})
	var te *livetransfer.TargetError
	if !errors.As(err, &te) || te.Code != "42P01" || strings.Contains(err.Error(), "topsecret") {
		t.Errorf("the error of a failed statement: %v", err)
	}
	if _, err := (&Target{Guard: &Guard{LocalAddrs: func() ([]netip.Addr, error) { return nil, nil }}, Conn: conn(PurposeTarget, "p_tgt", SSLVerifyFull, "127.0.0.1"), Secrets: sec("tgt-pass", true)}).QueryText(ctx, livetransfer.Stmt{SQL: "SELECT 1"}); !errors.As(err, &te) || te.Code != CodeAddressRefused {
		t.Errorf("the address rule: %v", err)
	}
	// A server that nobody listens on.
	dead := conn(PurposeSource, "p_src", SSLVerifyFull, "127.0.0.1")
	dead.Port = pgtest.FreePort(t)
	if r := probe(dead, sec("src-pass", true)); r.Code != CodeUnreachable || last(r) != "connect=false" {
		t.Errorf("a closed port: %+v", r)
	}
	// The rule of the address comes first: with no exception for the loopback nothing is connected to.
	strict := &Guard{LocalAddrs: func() ([]netip.Addr, error) { return nil, nil }}
	if r := strict.Probe(ctx, conn(PurposeSource, "p_src", SSLVerifyFull, "127.0.0.1"), sec("src-pass", true), 10*time.Second); r.Code != CodeAddressRefused || len(r.Checks) != 1 || r.Checks[0].Name != CheckAddress {
		t.Errorf("a loopback address: %+v", r)
	}
	// The password is nowhere in a result.
	if r := probe(conn(PurposeSource, "p_src", SSLVerifyFull, "127.0.0.1"), sec("nope", true)); strings.Contains(fmt.Sprintf("%+v", r), "nope") {
		t.Error("the password is in the result")
	}
	// The service tests a stored connection with its stored secrets and keeps the code, and nothing else of the answer.
	if _, err := admin.Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	store := NewMemStore(true)
	svc := &Service{Guard: g, Store: store, Records: livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		tx, err := sys.Begin(ctx)
		if err != nil {
			return err
		}
		if err := f(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
	}}}
	made, err := svc.Create(ctx, Actor{Name: "alice", OID: 1}, Input{Name: "src", Purpose: PurposeSource, Host: "127.0.0.1", Port: in.Port, Database: "postgres", User: "p_src",
		SSLMode: SSLVerifyFull, Secrets: sec("src-pass", true)})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Test(ctx, made.ID, 10*time.Second)
	if err != nil || res.Code != CodeOK || res.Version < 180000 {
		t.Fatalf("%+v %v", res, err)
	}
	got, _ := svc.Get(ctx, made.ID)
	if got.LastTestCode == nil || *got.LastTestCode != CodeOK || got.LastTestVersion == nil || *got.LastTestVersion != res.Version || got.LastTestAt == nil {
		t.Errorf("the result is not kept: %+v", got)
	}
	// A stored password that the server refuses is a result (auth_failed), kept as a code.
	store.Data[mustSecretID(t, sys)][SecretPassword] = []byte("changed-at-the-other-end")
	if res, err = svc.Test(ctx, made.ID, 10*time.Second); err != nil || res.Code != CodeAuthFailed {
		t.Errorf("%+v %v", res, err)
	}
	if got, _ = svc.Get(ctx, made.ID); got.LastTestCode == nil || *got.LastTestCode != CodeAuthFailed {
		t.Errorf("%+v", got)
	}
	// A secret that cannot be read is an error that shows nothing of the store, and a connection that is not there is not found.
	delete(store.Data, mustSecretID(t, sys))
	if _, err = svc.Test(ctx, made.ID, time.Second); err == nil || strings.Contains(err.Error(), "lt-conn") {
		t.Errorf("%v", err)
	}
	if _, err = svc.Test(ctx, made.ID+9, time.Second); err == nil {
		t.Error("a connection that is not there was tested")
	}
	// A server below the supported version is refused by the version check: shown with the numbers of the limits.
	if MinTargetVersion != 160000 || MinSourceVersion != 150000 {
		t.Error("the supported versions are 15 to 19 for a source and 16 to 19 for a target")
	}
}

func otherCA(t *testing.T) []byte {
	t.Helper()
	_, _, ca := tlsAuthority(t, t.TempDir())
	return ca
}

func mustSecretID(t *testing.T, c *pgx.Conn) string {
	t.Helper()
	var id string
	if err := c.QueryRow(context.Background(), "SELECT secret_id FROM kingres_cp.transfer_connection").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
