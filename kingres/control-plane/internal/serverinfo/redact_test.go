// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package serverinfo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"auth_failed DETAIL line",
			`Connection matched file "/data/pg_hba.conf" line 7: "host all all 10.0.0.0/8 ldap ldapserver=ldap.example.com ldapbasedn="dc=example,dc=com" ldapbinddn="cn=svc,dc=example,dc=com" ldapbindpasswd="s3cr3t pa$$ word" ldapsearchattribute=uid"`,
			`Connection matched file "/data/pg_hba.conf" line 7: "host all all 10.0.0.0/8 ldap ldapserver=ldap.example.com ldapbasedn="dc=example,dc=com" ldapbinddn="cn=svc,dc=example,dc=com" ldapbindpasswd=[redacted] ldapsearchattribute=uid"`},
		{"last option of the line",
			`Connection matched file "x" line 3: "hostssl all all all ldap ldapbindpasswd="hunter22""`,
			`Connection matched file "x" line 3: "hostssl all all all ldap ldapbindpasswd=[redacted]"`},
		{"unquoted", `rule ldap ldapbindpasswd=hunter22 ldapport=389`, `rule ldap ldapbindpasswd=[redacted] ldapport=389`},
		{"a quote inside the value", `ldapbindpasswd="ab""cd" ldapport=389`, `ldapbindpasswd=[redacted] ldapport=389`},
		{"escaped quotes", `{"detail":"ldap ldapbindpasswd=\"hunter22\" ldapport=389"}`, `{"detail":"ldap ldapbindpasswd=[redacted] ldapport=389"}`},
		{"cut line", `host all all all ldap ldapbindpasswd="hunter22 and the rest`, `host all all all ldap ldapbindpasswd=[redacted]`},
		{"upper case and spaces", `LDAPBINDPASSWD = "x y"`, `LDAPBINDPASSWD = [redacted]`},
		{"two rules", `a ldapbindpasswd="one" b ldapbindpasswd="two"`, `a ldapbindpasswd=[redacted] b ldapbindpasswd=[redacted]`},
		{"csvlog field", `"Connection matched file ""/data/pg_hba.conf"" line 7: ""host all all all ldap ldapbindpasswd=""s3cr3t"" ldapport=389"""`, `"Connection matched file ""/data/pg_hba.conf"" line 7: ""host all all all ldap ldapbindpasswd=[redacted] ldapport=389"""`},
		{"csvlog, password last in the line", `"x ldapbindpasswd=""hunter22"""`, `"x ldapbindpasswd=[redacted]"`},
		{"an empty value", `ldap ldapbindpasswd="" ldapport=389`, `ldap ldapbindpasswd=[redacted] ldapport=389`},
		{"nothing to hide", `connection received: host=127.0.0.1 port=5432`, `connection received: host=127.0.0.1 port=5432`},
	}
	for _, c := range cases {
		if got := Redact(c.in); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// ReadLogs is the one reader of the PostgreSQL log (listLogs, listThisServerLogs and the internal call that the leader makes to every server go through it).
func TestReadLogsRedactsTheBindPassword(t *testing.T) {
	dir := t.TempDir()
	log := "2026-12-04 10:00:00.123 UTC [4242] FATAL:  LDAP authentication failed for user \"bob\"\n" +
		"2026-12-04 10:00:00.123 UTC [4242] DETAIL:  Connection matched file \"/data/pg_hba.conf\" line 7: \"host all all all ldap ldapserver=l ldapbindpasswd=\"s3cr3t\" ldapbasedn=\"dc=x\"\"\n"
	if err := os.WriteFile(filepath.Join(dir, "postgresql-Fri.log"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	es, err := ReadLogs(dir, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 2 {
		t.Fatalf("%d entries", len(es))
	}
	for _, e := range es {
		if strings.Contains(e.Message, "s3cr3t") {
			t.Errorf("the password is in the entry: %s", e.Message)
		}
	}
	found := false
	for _, e := range es {
		found = found || strings.Contains(e.Message, "ldapbindpasswd=[redacted] ldapbasedn=")
	}
	if !found {
		t.Errorf("%+v", es)
	}
}
