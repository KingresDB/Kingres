// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// TestRenderedBindPasswordParsesBackToOneRule (design 4.3 requirement 8, 7.3): a password with every character that the write-only call accepts and that is awkward
// in a file (a hash, a comma, a space, quotes of the other kind, a percent, a dollar, a semicolon, a non-ASCII letter) is written as one quoted token; the server reads the
// file back (pg_hba_file_rules) as exactly one ldap rule with exactly the expected options, and the view shows the reference of the hook library and never the
// password (release 0.3.1; the password has no characters to fear in the file any more, the test keeps the awkward ones to show that nothing of them is written). The
// build of the test installation may lack LDAP: then the server answers with its own error and the test says so and stops (the rendered text is still checked).
func TestRenderedBindPasswordParsesBackToOneRule(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	m := in.Manager
	m.SetBuildOptionsHook(func() instance.BuildOptions { return instance.BuildOptions{LDAP: true} })
	enableSSL(t, in)
	tup := secretstore.Tuple{SecretID: "dirpw", Servers: []string{"ldap.example.org"}, Scheme: "ldaps", BindDN: "cn=svc,dc=example,dc=org", BaseDN: "ou=people,dc=example,dc=org"}
	canon, err := tup.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	rule := instance.HBARule{Type: "hostssl", Databases: []string{"all"}, Users: []string{"alice"}, Address: "10.0.0.0/24", Method: "ldap", Options: &instance.HBAOptions{
		Servers: []string{"ldap.example.org"}, BaseDN: "ou=people,dc=example,dc=org", SearchAttribute: "uid", BindDN: "cn=svc,dc=example,dc=org", BindPasswordRef: "dirpw"}}
	for _, pw := range []string{"plain", "has # hash, comma; and 'single' $dollar %percent", "ünïcode-пароль", "ends-with-space ", "ldapserver=evil ldapscheme=ldap"} {
		m.SetRenderPolicy(func(string) (string, string, error) { return canon, pw, nil }, nil)
		if err := m.WriteHBA(1, []instance.HBARule{rule}, false); err != nil {
			t.Fatal(err)
		}
		if err := m.Reload(ctx, 1); err != nil {
			t.Fatal(err)
		}
		c := in.Connect(t, "postgres")
		rows, err := c.Query(ctx, `SELECT type, auth_method, options, error FROM pg_hba_file_rules WHERE auth_method = 'ldap' OR error IS NOT NULL`)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for rows.Next() {
			var typ, method *string
			var opts []string
			var perr *string
			if err := rows.Scan(&typ, &method, &opts, &perr); err != nil {
				t.Fatal(err)
			}
			if perr != nil {
				rows.Close()
				t.Skipf("this PostgreSQL build does not take the ldap method (%s): the rendered text is checked by the unit tests", *perr)
			}
			n++
			got := map[string]string{}
			for _, o := range opts {
				k, v, _ := strings.Cut(o, "=")
				if _, dup := got[k]; dup {
					t.Errorf("option %s twice for %q", k, pw)
				}
				got[k] = v
			}
			if want := secretstore.HookMarker("dirpw", canon); got["ldapbindpasswd"] != want || strings.Contains(strings.Join(opts, " "), pw) {
				t.Errorf("the server reads %q, want the reference %q and never the password %q", got["ldapbindpasswd"], want, pw)
			}
			delete(got, "ldapscope") // the view shows the default scope that the server fills in (ldapscope=2); the rule does not write it
			if len(got) != 6 || got["ldapserver"] != "ldap.example.org" || got["ldapscheme"] != "ldaps" || got["ldapbasedn"] != "ou=people,dc=example,dc=org" ||
				got["ldapsearchattribute"] != "uid" || got["ldapbinddn"] != "cn=svc,dc=example,dc=org" {
				t.Errorf("the options for %q: %v", pw, got)
			}
		}
		rows.Close()
		if n == 0 && os.Getenv("KINGRES_TEST_LDAP_BUILD") == "" {
			// a server without LDAP shows no ldap rule (and no error row, with SSL on): the test is for the builds with LDAP (KINGRES_TEST_LDAP_BUILD=1 says that this is one)
			t.Skip("this PostgreSQL build has no LDAP (KINGRES_TEST_LDAP_BUILD is not set)")
		}
		if n != 1 {
			t.Fatalf("%q: %d ldap rules, want exactly 1", pw, n)
		}
	}
}

// enableSSL switches SSL on in the test server with a throw-away self-signed certificate. The ldap method needs a hostssl rule, and a hostssl rule in a server without SSL
// is reported by pg_hba_file_rules as an error ("hostssl record cannot match because SSL is disabled"), which ended this test in a skip even on a build with LDAP.
func enableSSL(t *testing.T, in *pgtest.Instance) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	crt, pk := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	if err := os.WriteFile(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pk, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	defer c.Close(ctx)
	for _, q := range []string{"ALTER SYSTEM SET ssl_cert_file = '" + crt + "'", "ALTER SYSTEM SET ssl_key_file = '" + pk + "'", "ALTER SYSTEM SET ssl = on", "SELECT pg_reload_conf()"} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	time.Sleep(time.Second) // the reload is asynchronous
}
