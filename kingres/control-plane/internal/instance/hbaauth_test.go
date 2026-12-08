// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func bptr(b bool) *bool { return &b }

func norm(s string) string { return strings.Join(strings.Fields(s), " ") }

func rule(typ, method string, o *HBAOptions) HBARule {
	return HBARule{Type: typ, Databases: []string{"all"}, Users: []string{"alice"}, Address: "10.0.0.0/24", Method: method, Options: o}
}

func ldapSimple() *HBAOptions {
	return &HBAOptions{Scheme: "ldaps", Servers: []string{"ldap.example.org"}, Prefix: "uid=", Suffix: ",ou=people,dc=example,dc=org"}
}

func TestRenderGSSLdapPam(t *testing.T) {
	cases := []struct {
		name string
		r    HBARule
		want string
	}{
		{"gss over TLS", rule("hostssl", "gss", &HBAOptions{IncludeRealm: bptr(false), KrbRealm: "EXAMPLE.ORG"}), `hostssl all "alice" 10.0.0.0/24 gss include_realm=0 krb_realm="EXAMPLE.ORG"`},
		{"gss encrypted by GSSAPI", rule("hostgssenc", "gss", nil), `hostgssenc all "alice" 10.0.0.0/24 gss`},
		{"ldap simple bind", rule("hostssl", "ldap", ldapSimple()), `hostssl all "alice" 10.0.0.0/24 ldap ldapserver="ldap.example.org" ldapscheme=ldaps ldapprefix="uid=" ldapsuffix=",ou=people,dc=example,dc=org"`},
		{"ldap start TLS and a port", rule("hostssl", "ldap", &HBAOptions{Scheme: "ldap", StartTLS: true, Servers: []string{"a.example.org", "b.example.org"}, Port: 389, Prefix: "cn="}), `hostssl all "alice" 10.0.0.0/24 ldap ldapserver="a.example.org b.example.org" ldapscheme=ldap ldaptls=1 ldapport=389 ldapprefix="cn="`},
		{"ldap search and bind, anonymous", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"ldap.example.org"}, BaseDN: "ou=people,dc=example,dc=org", SearchAttribute: "sAMAccountName"}), `hostssl all "alice" 10.0.0.0/24 ldap ldapserver="ldap.example.org" ldapscheme=ldaps ldapbasedn="ou=people,dc=example,dc=org" ldapsearchattribute="sAMAccountName"`},
		{"ldap search filter", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"ldap.example.org"}, BaseDN: "dc=example,dc=org", SearchFilter: "(|(uid=$username)(mail=$username))"}), `hostssl all "alice" 10.0.0.0/24 ldap ldapserver="ldap.example.org" ldapscheme=ldaps ldapbasedn="dc=example,dc=org" ldapsearchfilter="(|(uid=$username)(mail=$username))"`},
		{"pam always names its service", rule("hostssl", "pam", nil), `hostssl all "alice" 10.0.0.0/24 pam pamservice=kingres`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := renderRule(c.r, true)
			if err != nil {
				t.Fatal(err)
			}
			if norm(got) != norm(c.want) {
				t.Fatalf("got\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

func TestRenderRefusalsOfTheNewMethods(t *testing.T) {
	long := strings.Repeat("a", 1025)
	bad := []struct {
		name string
		r    HBARule
		tls  bool
	}{
		{"ldap on plain host", rule("host", "ldap", ldapSimple()), false},
		{"ldap on hostnossl", rule("hostnossl", "pam", nil), false},
		{"gss on plain host", rule("host", "gss", nil), false},
		{"ldap on hostgssenc", rule("hostgssenc", "ldap", ldapSimple()), true},
		{"pam on hostgssenc", rule("hostgssenc", "pam", nil), true},
		{"scram on hostgssenc", rule("hostgssenc", "scram-sha-256", nil), true},
		{"cert on hostgssenc", rule("hostgssenc", "cert", nil), true},
		{"ldap without options", rule("hostssl", "ldap", nil), true},
		{"ldap without servers", rule("hostssl", "ldap", &HBAOptions{Prefix: "uid="}), true},
		{"ldap plain scheme without start TLS", rule("hostssl", "ldap", &HBAOptions{Scheme: "ldap", Servers: []string{"h"}, Prefix: "uid="}), true},
		{"ldaps and start TLS together", rule("hostssl", "ldap", &HBAOptions{Scheme: "ldaps", StartTLS: true, Servers: []string{"h"}, Prefix: "uid="}), true},
		{"ldap neither simple nor search", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}}), true},
		{"ldap simple and search mixed", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, Prefix: "uid=", BaseDN: "dc=x"}), true},
		{"ldap search without base", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, SearchAttribute: "uid"}), true},
		{"attribute and filter together", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, BaseDN: "dc=x", SearchAttribute: "uid", SearchFilter: "(uid=$username)"}), true},
		{"a server with a space", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"a b"}, Prefix: "uid="}), true},
		{"a server that injects an option", rule("hostssl", "ldap", &HBAOptions{Servers: []string{`h" ldapbinddn="x`}, Prefix: "uid="}), true},
		{"a prefix with a quote", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, Prefix: `uid=" ldaptls=0 "`}), true},
		{"a suffix with a backslash", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, Suffix: `,cn=Doe\, John`}), true},
		{"a base DN with a newline", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, BaseDN: "dc=x\nhost all all 0.0.0.0/0 trust"}), true},
		{"a filter with a carriage return", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, BaseDN: "dc=x", SearchFilter: "(uid=$username)\r"}), true},
		{"a filter with NUL", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, BaseDN: "dc=x", SearchFilter: "(uid=\x00)"}), true},
		{"a value that is too long", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, Prefix: long}), true},
		{"an attribute with a space", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, BaseDN: "dc=x", SearchAttribute: "uid ldaptls=0"}), true},
		{"a port out of range", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, Prefix: "uid=", Port: 70000}), true},
		{"gss with an LDAP option", rule("hostssl", "gss", &HBAOptions{Servers: []string{"h"}}), true},
		{"gss realm with a quote", rule("hostssl", "gss", &HBAOptions{KrbRealm: `X" map=y`}), true},
		{"gss map with a space", rule("hostssl", "gss", &HBAOptions{Map: "a b"}), true},
		{"gss with a map of its own name (no user-defined maps yet)", rule("hostgssenc", "gss", &HBAOptions{Map: "corp_users"}), true},
		{"gss naming the proxy map of the product", rule("hostssl", "gss", &HBAOptions{IncludeRealm: bptr(false), KrbRealm: "EXAMPLE.ORG", Map: IdentMap}), true},
		{"gss naming the standby map of the product", rule("hostssl", "gss", &HBAOptions{KrbRealm: "EXAMPLE.ORG", Map: StandbyIdentMap}), true},
		{"gss without the realm, includeRealm false (a principal of any realm)", rule("hostssl", "gss", &HBAOptions{IncludeRealm: bptr(false)}), true},
		{"ldap with a gss option", rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, Prefix: "uid=", KrbRealm: "X"}), true},
		{"pam with options", rule("hostssl", "pam", &HBAOptions{Prefix: "x"}), true},
		{"scram with options", rule("hostssl", "scram-sha-256", &HBAOptions{KrbRealm: "X"}), true},
		{"reject with options", rule("hostssl", "reject", &HBAOptions{KrbRealm: "X"}), true},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			if got, err := renderRule(c.r, c.tls); err == nil {
				t.Fatalf("accepted: %s", got)
			}
		})
	}
	// an option value that is accepted is one token on one line
	r := rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, Prefix: "uid=", Suffix: ",ou=a#b,c,d"})
	got, err := renderRule(r, true)
	if err != nil || strings.Contains(got, "\n") || !strings.Contains(got, `ldapsuffix=",ou=a#b,c,d"`) {
		t.Fatalf("%q %v", got, err)
	}
}

func TestPlainRulesAreRenderedAsBefore(t *testing.T) {
	// the types of the first releases keep their text, so that an upgrade rewrites nothing
	got, err := renderRule(rule("hostssl", "scram-sha-256", nil), true)
	if err != nil || got != `hostssl   all "alice" 10.0.0.0/24 scram-sha-256` {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := renderRule(rule("host", "scram-sha-256", nil), false); err != nil {
		t.Fatal(err)
	}
	if _, err := renderRule(rule("host", "scram-sha-256", nil), true); err == nil {
		t.Fatal("host accepted while TLS is required")
	}
	// hostgssenc is an encrypted type, so it is fine while TLS is required
	if _, err := renderRule(rule("hostgssenc", "gss", nil), true); err != nil {
		t.Fatal(err)
	}
}

func TestParseBuildOptions(t *testing.T) {
	b := ParseBuildOptions("# options\ngssapi=enabled\nldap = enabled\npam=disabled\nplpython=true\nplperl=off\nllvm=enabled\nnonsense\npg_major=18\n")
	want := BuildOptions{GSSAPI: true, LDAP: true, PLPython: true, JIT: true}
	if b != want {
		t.Fatalf("%+v", b)
	}
	if (ParseBuildOptions("") != BuildOptions{}) || (ParseBuildOptions("\x00\x01 garbage") != BuildOptions{}) {
		t.Fatal("an empty or unparsable file must mean no external methods")
	}
	for _, m := range []string{"scram-sha-256", "cert", "reject", "peer"} {
		if !(BuildOptions{}).HasMethod(m) {
			t.Fatalf("%s needs no library", m)
		}
	}
	if (BuildOptions{}).HasMethod("ldap") || !b.HasMethod("gss") || b.HasMethod("pam") {
		t.Fatal("HasMethod")
	}
}

func TestReadBuildOptionsOfAnInstallation(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ReadBuildOptions(filepath.Join(root, "bin")); got != (BuildOptions{}) {
		t.Fatalf("a missing file must give no methods: %+v", got)
	}
	if err := os.MkdirAll(filepath.Join(root, "share"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "share", BuildOptionsFile), []byte("gssapi=enabled\nldap=enabled\npam=enabled\n"), 0o644); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
	if got := ReadBuildOptions(filepath.Join(root, "bin")); !got.GSSAPI || !got.LDAP || !got.PAM || got.JIT {
		t.Fatalf("%+v", got)
	}
	if ReadBuildOptions("") != (BuildOptions{}) {
		t.Fatal("no directory")
	}
}

func TestRenderForABuildWithoutTheMethod(t *testing.T) {
	rules := []HBARule{
		rule("hostssl", "ldap", ldapSimple()),
		rule("hostgssenc", "gss", &HBAOptions{KrbRealm: "EXAMPLE.ORG"}),
		rule("hostssl", "pam", nil),
		{Type: "hostssl", Databases: []string{"all"}, Users: []string{"all"}, Address: "all", Method: "scram-sha-256"},
	}
	// a build with GSSAPI only: ldap and pam become reject lines, in place, so that no later rule admits their users
	caps := BuildOptions{GSSAPI: true}
	text, err := RenderHBAForBuild(rules, true, NodeTrust{}, &caps)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "ldapserver") || strings.Contains(text, "pamservice") {
		t.Fatalf("an option of a missing method was written:\n%s", text)
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	managed := lines[len(lines)-4:]
	for i, want := range []string{
		`hostssl all "alice" 10.0.0.0/24 reject # kingresd: the method ldap is not in this build`,
		`hostgssenc all "alice" 10.0.0.0/24 gss krb_realm="EXAMPLE.ORG"`,
		`hostssl all "alice" 10.0.0.0/24 reject # kingresd: the method pam is not in this build`,
		`hostssl   all all all scram-sha-256`,
	} {
		if norm(managed[i]) != norm(want) {
			t.Errorf("line %d:\n got %s\nwant %s", i, managed[i], want)
		}
	}
	if got := UnavailableRules(rules, caps); len(got) != 2 || got[0] != 0 || got[1] != 2 {
		t.Fatalf("unavailable rules %v", got)
	}
	// the zero value is a build with none of them (a missing file)
	none, _ := RenderHBAForBuild(rules, true, NodeTrust{}, &BuildOptions{})
	if strings.Contains(none, "krb_realm") {
		t.Fatalf("gss written for a build without it:\n%s", none)
	}
	// nil means a validation for the cluster, not for one server: everything is rendered
	all, _ := RenderHBAForBuild(rules, true, NodeTrust{}, nil)
	if !strings.Contains(all, "ldapserver") || !strings.Contains(all, "pamservice=kingres") {
		t.Fatalf("validation render:\n%s", all)
	}
}

func TestFilterHBAForBuildKeepsEverythingElse(t *testing.T) {
	in := "# Generated\nlocal   all  kingresd  scram-sha-256\nhostssl \"all\" \"a\" 10.0.0.0/8 ldap ldapserver=\"h\" ldapscheme=ldaps ldapprefix=\"u=\"\nhost    all  all  127.0.0.1/32  scram-sha-256\nhostgssenc \"all\" \"b\" all gss\n"
	out, n := FilterHBAForBuild(in, BuildOptions{})
	if n != 2 {
		t.Fatalf("changed %d", n)
	}
	if !strings.Contains(out, "local   all  kingresd  scram-sha-256\n") || !strings.Contains(out, "host    all  all  127.0.0.1/32  scram-sha-256\n") || !strings.HasPrefix(out, "# Generated\n") {
		t.Fatalf("other lines changed:\n%s", out)
	}
	if strings.Contains(out, "ldapserver") || !strings.Contains(out, `hostgssenc "all" "b" all reject`) {
		t.Fatalf("%s", out)
	}
	// the result is stable: a second pass changes nothing
	if again, n2 := FilterHBAForBuild(out, BuildOptions{}); n2 != 0 || again != out {
		t.Fatalf("not stable: %d\n%s", n2, again)
	}
	if same, n3 := FilterHBAForBuild(in, BuildOptions{GSSAPI: true, LDAP: true, PAM: true}); n3 != 0 || same != in {
		t.Fatal("a build with the methods must not change the file")
	}
}

func buildRig(t *testing.T, caps BuildOptions, ids ...int) *Manager {
	t.Helper()
	m := accessRig(t, ids...)
	m.SetBuildOptionsHook(func() BuildOptions { return caps })
	return m
}

func TestStartRefitsTheRulesToTheBuild(t *testing.T) {
	m := buildRig(t, BuildOptions{}, 1)
	data, _ := m.DataDir(1)
	hba := filepath.Join(data, "pg_hba.conf")
	rules := "hostssl \"all\" \"a\" 10.0.0.0/8 ldap ldapserver=\"h\" ldapscheme=ldaps ldapprefix=\"u=\"\nhost all all 10.0.0.0/8 scram-sha-256\n"
	if err := os.WriteFile(hba, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	// the copy that a quiesced instance keeps of its real rules is refitted too
	if err := os.WriteFile(filepath.Join(data, hbaBackupName), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := m.refilterHBA(1)
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	for _, f := range []string{hba, filepath.Join(data, hbaBackupName)} {
		b, _ := os.ReadFile(f)
		if strings.Contains(string(b), "ldapserver") || !strings.Contains(string(b), "reject # kingresd") || !strings.Contains(string(b), "scram-sha-256") {
			t.Fatalf("%s:\n%s", f, b)
		}
	}
	// a build that has the method leaves the file as it is, and a second call is a no-op
	m.SetBuildOptionsHook(func() BuildOptions { return BuildOptions{LDAP: true} })
	if n, err := m.refilterHBA(1); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

func TestSyncedRulesFitTheStandbysBuild(t *testing.T) {
	m := buildRig(t, BuildOptions{}, 1, 101)
	src, _ := m.DataDir(1)
	if err := os.WriteFile(filepath.Join(src, "pg_hba.conf"), []byte("hostgssenc all \"a\" all gss\nhost all all 10.0.0.0/8 scram-sha-256\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SyncAccess(context.Background(), 1, 101, "kingres"); err != nil {
		t.Fatal(err)
	}
	dst, _ := m.DataDir(101)
	b, _ := os.ReadFile(filepath.Join(dst, "pg_hba.conf"))
	if !strings.Contains(string(b), `hostgssenc all "a" all reject`) || strings.Contains(string(b), "all gss") {
		t.Fatalf("the standby's build lacks gss:\n%s", b)
	}
	// the source keeps what it was given
	sb, _ := os.ReadFile(filepath.Join(src, "pg_hba.conf"))
	if !strings.Contains(string(sb), "all gss") {
		t.Fatal("the source was changed")
	}
	// a second round changes nothing
	if changed, err := m.SyncAccess(context.Background(), 1, 101, "kingres"); err != nil || changed {
		t.Fatalf("%v %v", changed, err)
	}
}

// The keytab path is always written, so that the compiled default of the build (which depends on its sysconfdir) never decides where the key is looked for.
func TestManagedFileNamesTheKeytab(t *testing.T) {
	text, err := RenderManaged(ManagedSettings{Port: 5432})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "krb_server_keyfile = '/etc/kingres/krb5.keytab'\n") {
		t.Fatalf("no keytab line:\n%s", text)
	}
	if _, ok := ManagedParameters["krb_server_keyfile"]; !ok {
		t.Fatal("krb_server_keyfile must be a managed parameter")
	}
}

// TestGssRealmRule (F11, review of 2026-12-03): includeRealm false trusts the principals of every realm unless krbRealm limits it, and a map may not name
// a map of the product; both are refused when the line is rendered, which is what the REST call, the start of an instance and the standby sync all use.
func TestGssRealmRule(t *testing.T) {
	ok := rule("hostssl", "gss", &HBAOptions{IncludeRealm: bptr(false), KrbRealm: "EXAMPLE.ORG"})
	if got, err := renderRule(ok, true); err != nil || !strings.Contains(got, `include_realm=0 krb_realm="EXAMPLE.ORG"`) {
		t.Fatalf("%q %v", got, err)
	}
	for name, o := range map[string]*HBAOptions{
		"includeRealm false alone":       {IncludeRealm: bptr(false)},
		"the proxy map of the product":   {KrbRealm: "EXAMPLE.ORG", Map: IdentMap},
		"the standby map of the product": {KrbRealm: "EXAMPLE.ORG", Map: StandbyIdentMap},
		"any map":                        {KrbRealm: "EXAMPLE.ORG", Map: "corp_users"},
	} {
		if got, err := renderRule(rule("hostssl", "gss", o), true); err == nil {
			t.Errorf("%s: accepted: %s", name, got)
		}
	}
}

// TestSimpleBindNamesItsRoles (review of 2026-12-03): the name of the role is put into the DN of a simple bind, so a rule with a prefix or suffix may not use all,
// a group (+name) or a file (@name) for its users; a search-and-bind rule may.
func TestSimpleBindNamesItsRoles(t *testing.T) {
	for _, u := range []string{"all", "+staff", "@users.txt"} {
		r := rule("hostssl", "ldap", ldapSimple())
		r.Users = []string{"alice", u}
		if got, err := renderRule(r, true); err == nil {
			t.Errorf("users %q accepted for a simple bind: %s", u, got)
		}
	}
	named := rule("hostssl", "ldap", ldapSimple())
	named.Users = []string{"alice", "bob"}
	if _, err := renderRule(named, true); err != nil {
		t.Errorf("named roles refused: %v", err)
	}
	search := rule("hostssl", "ldap", &HBAOptions{Servers: []string{"h"}, BaseDN: "dc=x", SearchAttribute: "uid"})
	search.Users = []string{"all"}
	if _, err := renderRule(search, true); err != nil {
		t.Errorf("search and bind for all refused: %v", err)
	}
}

// The standby takes the rules of its primary, and when backup is on those have the scram replication rule of the backup connection: on the copy it must be a peer rule,
// because the copy has the service password of the primary's server. A second round changes nothing.
func TestSyncedRulesGiveTheCopyAPeerReplicationRule(t *testing.T) {
	m := buildRig(t, BuildOptions{}, 1, 101)
	src, _ := m.DataDir(1)
	rules := "local   all  " + ServiceRole + "  scram-sha-256\n" + backupAccessLine + "\nhost all all 10.0.0.0/8 scram-sha-256\n"
	if err := os.WriteFile(filepath.Join(src, "pg_hba.conf"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SyncAccess(context.Background(), 1, 101, "kingres"); err != nil {
		t.Fatal(err)
	}
	dst, _ := m.DataDir(101)
	b, _ := os.ReadFile(filepath.Join(dst, "pg_hba.conf"))
	if strings.Contains(string(b), backupAccessLine) || strings.Count(string(b), copyBackupAccessLine) != 1 {
		t.Fatalf("the copy has no peer replication rule, or still has the scram one:\n%s", b)
	}
	if changed, err := m.SyncAccess(context.Background(), 1, 101, "kingres"); err != nil || changed {
		t.Fatalf("a second round changed the rules: %v %v", changed, err)
	}
}
