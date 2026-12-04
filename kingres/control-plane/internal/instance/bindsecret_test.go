// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

func searchBind(ref string) HBARule {
	return rule("hostssl", "ldap", &HBAOptions{Servers: []string{"ldap.example.org"}, BaseDN: "ou=people,dc=example,dc=org", SearchAttribute: "uid",
		BindDN: "cn=svc,dc=example,dc=org", BindPasswordRef: ref})
}

func canon(t *testing.T, ref string) string {
	t.Helper()
	c, err := secretstore.Tuple{SecretID: ref, Servers: []string{"ldap.example.org"}, Scheme: "ldaps", BindDN: "cn=svc,dc=example,dc=org", BaseDN: "ou=people,dc=example,dc=org"}.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func lastLine(text string) string {
	l := strings.Split(strings.TrimSpace(text), "\n")
	return l[len(l)-1]
}

func TestBindDnAndReferenceTogether(t *testing.T) {
	for name, o := range map[string]*HBAOptions{
		"bindDn alone":    {Servers: []string{"h"}, BaseDN: "dc=x", BindDN: "cn=a"},
		"reference alone": {Servers: []string{"h"}, BaseDN: "dc=x", BindPasswordRef: "r"},
	} {
		if _, err := renderRule(rule("hostssl", "ldap", o), true); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// together, for validation: the rule is valid and no password is written
	line, err := renderRule(searchBind("dirpw"), true)
	if err != nil || !strings.Contains(line, `ldapbinddn="cn=svc,dc=example,dc=org"`) || strings.Contains(line, "ldapbindpasswd") {
		t.Fatalf("%q %v", line, err)
	}
}

func TestFilterNeedsUsername(t *testing.T) {
	ok := &HBAOptions{Servers: []string{"h"}, BaseDN: "dc=x", SearchFilter: "(|(uid=$username)(mail=$username))"}
	if _, err := renderRule(rule("hostssl", "ldap", ok), true); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"(objectClass=person)", "(uid=bob)", strings.Repeat("$username", 9)} {
		o := *ok
		o.SearchFilter = f
		if _, err := renderRule(rule("hostssl", "ldap", &o), true); err == nil {
			t.Errorf("filter %q accepted", f)
		}
	}
}

func TestMissingStaleOrUnreadableSecretRendersReject(t *testing.T) {
	rules := []HBARule{searchBind("dirpw"), rule("hostssl", "scram-sha-256", nil)}
	good := func(string) (string, string, error) { return canon(t, "dirpw"), "pa55 word#", nil }
	text, err := RenderHBAForBuildSecrets(rules, true, NodeTrust{}, nil, good)
	if err != nil {
		t.Fatal(err)
	}
	if l := strings.Split(strings.TrimSpace(text), "\n"); !strings.Contains(l[len(l)-2], `ldapbindpasswd="pa55 word#"`) {
		t.Fatalf("the password of the active slot is rendered:\n%s", text)
	}
	cases := map[string]SecretResolver{
		"no active slot":    func(string) (string, string, error) { return "", "", errors.New("not found") },
		"unreadable":        func(string) (string, string, error) { return "", "", errors.New("unreadable") },
		"another tuple":     func(string) (string, string, error) { return canon(t, "other"), "x", nil },
		"an empty password": func(string) (string, string, error) { return canon(t, "dirpw"), "", nil },
		"a quote in it":     func(string) (string, string, error) { return canon(t, "dirpw"), `a"b`, nil },
		"a backslash in it": func(string) (string, string, error) { return canon(t, "dirpw"), `a\b`, nil },
		"a newline in it":   func(string) (string, string, error) { return canon(t, "dirpw"), "a\nhost all all 0.0.0.0/0 trust", nil },
	}
	for name, res := range cases {
		out, err := RenderHBAForBuildSecrets(rules, true, NodeTrust{}, nil, res)
		if err != nil {
			t.Errorf("%s: the whole write failed: %v", name, err)
			continue
		}
		l := strings.Split(strings.TrimSpace(out), "\n")
		bad, next := l[len(l)-2], l[len(l)-1]
		if !strings.Contains(bad, " reject # kingresd: the stored bind password") || strings.Contains(out, "ldapbindpasswd") || strings.Contains(out, "ldapbinddn") || strings.Contains(out, "trust") {
			t.Errorf("%s: %q", name, bad)
		}
		if !strings.Contains(next, "scram-sha-256") { // the rest of the file is written
			t.Errorf("%s: the next rule is lost: %q", name, next)
		}
	}
}

func TestTupleIsCheckedAtRenderAgainstEveryMember(t *testing.T) {
	stored := canon(t, "dirpw")
	res := func(string) (string, string, error) { return stored, "pw", nil }
	for name, mod := range map[string]func(*HBAOptions){
		"servers":  func(o *HBAOptions) { o.Servers = []string{"evil.example.org"} },
		"port":     func(o *HBAOptions) { o.Port = 637 },
		"startTls": func(o *HBAOptions) { o.StartTLS, o.Scheme = true, "ldap" },
		"bindDn":   func(o *HBAOptions) { o.BindDN = "cn=other,dc=example,dc=org" },
		"baseDn":   func(o *HBAOptions) { o.BaseDN = "dc=elsewhere" },
		"ref":      func(o *HBAOptions) { o.BindPasswordRef = "another" },
	} {
		r := searchBind("dirpw")
		mod(r.Options)
		out, err := RenderHBAForBuildSecrets([]HBARule{r}, true, NodeTrust{}, nil, res)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(out, "ldapbindpasswd") || !strings.Contains(lastLine(out), "reject # kingresd: the stored bind password") {
			t.Errorf("%s: the password was rendered for a rule of another tuple: %s", name, lastLine(out))
		}
	}
	// the canonical forms of the same tuple compare equal: an upper-case host and the explicit default port
	r := searchBind("dirpw")
	r.Options.Servers = []string{"LDAP.Example.org"}
	r.Options.Port = 636
	out, _ := RenderHBAForBuildSecrets([]HBARule{r}, true, NodeTrust{}, nil, res)
	if !strings.Contains(lastLine(out), "ldapbindpasswd") {
		t.Errorf("the same tuple in another spelling was refused: %s", lastLine(out))
	}
}

// TestARealWriteWithoutAResolverIsAReject (review of 2026-12-03): a server whose manager has no resolver of stored secrets must not write a rule with a bind DN and
// no password (a bind that a directory may take for an anonymous one): the line is a reject line. The validation of a request (the zero policy) still accepts the rule.
func TestARealWriteWithoutAResolverIsAReject(t *testing.T) {
	rules := []HBARule{searchBind("dirpw")}
	real, err := RenderHBAForBuildPolicy(rules, true, NodeTrust{}, nil, RenderPolicy{Real: true})
	if err != nil {
		t.Fatal(err)
	}
	if l := lastLine(real); strings.Contains(l, "ldapbinddn") || !strings.Contains(l, " reject # "+RejectSecretMarker) {
		t.Fatalf("the real write has the line %q", l)
	}
	for _, l := range strings.Split(real, "\n") {
		if strings.Contains(l, "ldapbinddn") {
			t.Fatalf("a bind DN without a password is written: %q", l)
		}
	}
	val, err := RenderHBAForBuildPolicy(rules, true, NodeTrust{}, nil, RenderPolicy{})
	if err != nil || !strings.Contains(val, "ldapbinddn=") {
		t.Fatalf("the validation of a request refused the rule: %v", err)
	}
	// the manager's own policy is a real one
	if !(&Manager{}).policy().Real {
		t.Fatal("m.policy() is not a real render")
	}
}
