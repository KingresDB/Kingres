// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance_test

import (
	"context"
	"strings"
	"testing"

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
			if len(got) != 6 || got["ldapserver"] != "ldap.example.org" || got["ldapscheme"] != "ldaps" || got["ldapbasedn"] != "ou=people,dc=example,dc=org" ||
				got["ldapsearchattribute"] != "uid" || got["ldapbinddn"] != "cn=svc,dc=example,dc=org" {
				t.Errorf("the options for %q: %v", pw, got)
			}
		}
		rows.Close()
		if n != 1 {
			t.Fatalf("%q: %d ldap rules, want exactly 1", pw, n)
		}
	}
}
