// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func searchRule(ref string, mod func(*api.NetworkRuleOptions)) api.NetworkAccessRule {
	o := &api.NetworkRuleOptions{Servers: []string{"ldap.example.org"}, BaseDN: "ou=people,dc=example,dc=org", SearchAttribute: "uid",
		BindDN: "cn=svc,dc=example,dc=org", BindPasswordRef: ref, AcknowledgeClearPassword: true}
	if mod != nil {
		mod(o)
	}
	return api.NetworkAccessRule{Type: "hostssl", Databases: []string{"all"}, Users: []string{"alice"}, Address: "10.0.0.0/8", Method: "ldap", Options: o}
}

func ruleWorld(t *testing.T) *secWorld {
	w := newSecWorld(t, "a", "b")
	w.stage("dir", "pw")
	w.leaderOps().loginRolesOverride = func(context.Context) ([]string, error) { return []string{"alice", "bob"}, nil }
	w.leaderOps().refUsedOverride = func(string) bool { return false }
	return w
}

func wantUnprocessable(t *testing.T, err error, sub string) {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) || p.Status != 422 || !strings.Contains(secJSON(p), sub) {
		t.Fatalf("want 422 with %q, got %v", sub, err)
	}
}

// A rule that names a reference must carry the tuple of the record, in every member (design A.2): the canonical forms compare equal, every other change is 422.
func TestRuleTupleIsCheckedAtTheRequest(t *testing.T) {
	w := ruleWorld(t)
	ctx := context.Background()
	o := w.leaderOps()
	if err := o.checkLdapRules(ctx, []api.NetworkAccessRule{searchRule("dir", nil)}, nil); err != nil {
		t.Fatal(err)
	}
	// the canonical forms: upper-case host, explicit default port
	if err := o.checkLdapRules(ctx, []api.NetworkAccessRule{searchRule("dir", func(x *api.NetworkRuleOptions) { x.Servers = []string{"LDAP.example.org"}; x.Port = 636 })}, nil); err != nil {
		t.Fatalf("canonical forms must be equal: %v", err)
	}
	for name, mod := range map[string]func(*api.NetworkRuleOptions){
		"servers":  func(x *api.NetworkRuleOptions) { x.Servers = []string{"evil.example.org"} },
		"port":     func(x *api.NetworkRuleOptions) { x.Port = 637 },
		"scheme":   func(x *api.NetworkRuleOptions) { x.Scheme, x.StartTLS = "ldap", true },
		"startTls": func(x *api.NetworkRuleOptions) { x.StartTLS = true },
		"bindDn":   func(x *api.NetworkRuleOptions) { x.BindDN = "cn=other,dc=example,dc=org" },
		"baseDn":   func(x *api.NetworkRuleOptions) { x.BaseDN = "dc=elsewhere" },
	} {
		wantUnprocessable(t, o.checkLdapRules(ctx, []api.NetworkAccessRule{searchRule("dir", mod)}, nil), "tuple_differs")
		_ = name
	}
	wantUnprocessable(t, o.checkLdapRules(ctx, []api.NetworkAccessRule{searchRule("nope", nil)}, nil), "not_found")
}

func TestExposureIsAcknowledgedByTheFirstRule(t *testing.T) {
	w := ruleWorld(t)
	ctx := context.Background()
	o := w.leaderOps()
	noAck := searchRule("dir", func(x *api.NetworkRuleOptions) { x.AcknowledgeClearPassword = false })
	wantUnprocessable(t, o.checkLdapRules(ctx, []api.NetworkAccessRule{noAck}, nil), "acknowledgeClearPassword")
	// a rule set that resends a rule of the revision in force does not need it again, and neither does a reference that an earlier revision used
	if err := o.checkLdapRules(ctx, []api.NetworkAccessRule{noAck}, []api.NetworkAccessRule{searchRule("dir", nil)}); err != nil {
		t.Fatal(err)
	}
	o.refUsedOverride = func(ref string) bool { return ref == "dir" }
	if err := o.checkLdapRules(ctx, []api.NetworkAccessRule{noAck}, nil); err != nil {
		t.Fatal(err)
	}
}

// TestExternalRoleNames (F7, N4): an ldap rule for users all is refused while any login role has a name outside the allow list; a NOLOGIN role does not stop it
// (the list holds login roles only); listing other users does not match the role; a role created by SQL later raises the alert, critical for a simple bind.
func TestExternalRoleNames(t *testing.T) {
	w := ruleWorld(t)
	ctx := context.Background()
	o := w.leaderOps()
	all := searchRule("dir", func(x *api.NetworkRuleOptions) {})
	all.Users = []string{"all"}
	o.loginRolesOverride = func(context.Context) ([]string, error) { return []string{"alice", "bob,ou=admins"}, nil }
	wantUnprocessable(t, o.checkLdapRules(ctx, []api.NetworkAccessRule{all}, nil), "unsafe_role_name")
	// the rule that lists only alice does not match the unsafe role
	if err := o.checkLdapRules(ctx, []api.NetworkAccessRule{searchRule("dir", nil)}, nil); err != nil {
		t.Fatal(err)
	}
	// a NOLOGIN role is not in the list of login roles
	o.loginRolesOverride = func(context.Context) ([]string, error) { return []string{"alice"}, nil }
	if err := o.checkLdapRules(ctx, []api.NetworkAccessRule{all}, nil); err != nil {
		t.Fatalf("a NOLOGIN role with an odd name must not stop a rule: %v", err)
	}
	// every character of the allow list passes, and the injection characters do not
	for _, n := range []string{"a.b_c-d@e", "Bob9"} {
		if !ldapRoleNameRE.MatchString(n) {
			t.Errorf("%q refused", n)
		}
	}
	for _, n := range []string{"a,b", "a+b", "a=b", "a\"b", "a<b", "a>b", "a;b", "a\\b", "a*b", "a(b", "a)b", "a/b", "a#b", "a|b", "a&b", "a!b", "a~b", "a b", "a\nb", "é"} {
		if ldapRoleNameRE.MatchString(n) {
			t.Errorf("%q accepted", n)
		}
	}
	// the monitor: a role made by SQL after the rule was stored
	w.rules = []api.NetworkAccessRule{all}
	o.loginRolesOverride = func(context.Context) ([]string, error) { return []string{"alice", "bob,ou=admins"}, nil }
	if err := o.CheckLdapRoleNames(ctx, w.alerts); err != nil {
		t.Fatal(err)
	}
	key := partsched.OpenAlert{Kind: AlertLdapRoleNameUnsafe, Subject: "role:bob,ou=admins"}
	if _, ok := w.alerts.open[key]; !ok || len(w.alerts.open) != 1 {
		t.Fatalf("search and bind raises the alert: %v", w.alerts.open)
	}
	// a rename to a safe name clears it; a simple bind makes it critical
	o.loginRolesOverride = func(context.Context) ([]string, error) { return []string{"alice", "bob"}, nil }
	_ = o.CheckLdapRoleNames(ctx, w.alerts)
	if len(w.alerts.open) != 0 {
		t.Fatalf("%v", w.alerts.open)
	}
	simple := api.NetworkAccessRule{Type: "hostssl", Method: "ldap", Users: []string{"all"}, Options: &api.NetworkRuleOptions{Prefix: "uid=", Suffix: ",dc=x"}}
	w.rules = []api.NetworkAccessRule{simple}
	o.loginRolesOverride = func(context.Context) ([]string, error) { return []string{"x,ou=admins"}, nil }
	sev := &sevSink{secAlerts: w.alerts}
	_ = o.CheckLdapRoleNames(ctx, sev)
	if sev.last != "critical" {
		t.Fatalf("a simple bind is critical, got %q", sev.last)
	}
	sev2 := &sevSink{secAlerts: w.alerts}
	w.rules = []api.NetworkAccessRule{all}
	_ = o.CheckLdapRoleNames(ctx, sev2)
	if sev2.last != "warning" {
		t.Fatalf("search and bind is a warning, got %q", sev2.last)
	}
}

type sevSink struct {
	*secAlerts
	last string
}

func (s *sevSink) Raise(ctx context.Context, kind, sev, subject, msg string) error {
	s.last = sev
	return s.secAlerts.Raise(ctx, kind, sev, subject, msg)
}

func TestRuleTlsIsRefusedAtTheRequest(t *testing.T) {
	w := ruleWorld(t)
	o := w.leaderOps()
	o.hostFactsOverride = func(_ context.Context, s string) (api.ServerPackageState, error) {
		return api.ServerPackageState{BuildOptions: api.ServerBuildOptions{LDAP: true}, LdapTLS: api.LdapTLSState{Verified: s != "b", Request: "allow"}}, nil
	}
	wantUnprocessable(t, o.checkLdapRules(context.Background(), []api.NetworkAccessRule{searchRule("dir", nil)}, nil), "ldap_tls_unverified")
	// a simple bind and an anonymous search are refused too: they send the password of every user
	simple := api.NetworkAccessRule{Type: "hostssl", Method: "ldap", Users: []string{"alice"}, Options: &api.NetworkRuleOptions{Servers: []string{"h"}, Prefix: "uid="}}
	wantUnprocessable(t, o.checkLdapRules(context.Background(), []api.NetworkAccessRule{simple}, nil), "ldap_tls_unverified")
}
