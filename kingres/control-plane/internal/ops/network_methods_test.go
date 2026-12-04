// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func netRule(method, addr string, users ...string) api.NetworkAccessRule {
	typ := "hostssl"
	if method == "gss" {
		typ = "hostgssenc"
	}
	return api.NetworkAccessRule{Type: typ, Databases: []string{"all"}, Users: users, Address: addr, Method: method}
}

// The console signs in from the server itself, so a first rule for 127.0.0.1 that is not a password method locks the administrator out, whatever the address
// of the browser is.
func TestConsoleLockOutOfTheNewMethods(t *testing.T) {
	cases := []struct {
		name  string
		rules []api.NetworkAccessRule
		want  bool
	}{
		{"scram first for the loopback", []api.NetworkAccessRule{netRule("scram-sha-256", "127.0.0.1/32", "admin"), netRule("ldap", "all", "all")}, false},
		{"ldap first for the loopback", []api.NetworkAccessRule{netRule("ldap", "127.0.0.1/32", "admin"), netRule("scram-sha-256", "all", "all")}, true},
		{"gss first for all addresses", []api.NetworkAccessRule{netRule("gss", "all", "all")}, true},
		{"pam first for the network of the loopback", []api.NetworkAccessRule{netRule("pam", "127.0.0.0/8", "all")}, true},
		{"reject first", []api.NetworkAccessRule{netRule("reject", "127.0.0.1/32", "admin")}, true},
		{"a rule for the browser's network does not matter", []api.NetworkAccessRule{netRule("ldap", "10.0.0.0/24", "admin"), netRule("scram-sha-256", "all", "admin")}, false},
		{"a rule for another role does not matter", []api.NetworkAccessRule{netRule("ldap", "all", "alice"), netRule("scram-sha-256", "all", "admin")}, false},
		{"the first match wins, not the last", []api.NetworkAccessRule{netRule("scram-sha-256", "all", "admin"), netRule("ldap", "all", "all")}, false},
		{"no rule for the loopback", []api.NetworkAccessRule{netRule("ldap", "10.0.0.0/8", "all")}, false},
	}
	for _, c := range cases {
		if got := wouldLockOutConsole(c.rules, "admin"); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestUsesExternalMethod(t *testing.T) {
	got := usesExternalMethod([]api.NetworkAccessRule{netRule("scram-sha-256", "all", "all"), netRule("cert", "all", "all"), netRule("ldap", "all", "x"), netRule("pam", "all", "y")})
	if len(got) != 2 || !got["ldap"] || !got["pam"] {
		t.Fatalf("%v", got)
	}
}

// A rule set that brings a method into use is refused while a server of the cluster was built without it, and the problem names the server and the method.
func TestARuleSetIsRefusedWhileAServerLacksTheMethod(t *testing.T) {
	a, b := goodState("a"), goodState("b")
	b.BuildOptions.LDAP = false
	c := packageRig(t, map[string]*api.ServerPackageState{"a": &a, "b": &b}, "a", "b")
	o := c.leader()
	next := []api.NetworkAccessRule{netRule("ldap", "10.0.0.0/8", "all")}
	err := o.refuseMissingMethods(context.Background(), next, nil)
	if err == nil {
		t.Fatal("accepted")
	}
	var p *problem.Problem
	if !errors.As(err, &p) {
		t.Fatalf("%T %v", err, err)
	}
	if !strings.Contains(strings.Join(fieldMessages(p), " "), "server b was built without the authentication method ldap") {
		t.Fatalf("%v", fieldMessages(p))
	}
	// a method that the stored rules use already does not block an unrelated change
	if err := o.refuseMissingMethods(context.Background(), next, next); err != nil {
		t.Fatalf("refused an unrelated change: %v", err)
	}
	// a method that every server has
	if err := o.refuseMissingMethods(context.Background(), []api.NetworkAccessRule{netRule("gss", "all", "all")}, nil); err != nil {
		t.Fatal(err)
	}
	// no new method, nothing asked
	if err := o.refuseMissingMethods(context.Background(), []api.NetworkAccessRule{netRule("scram-sha-256", "all", "all")}, nil); err != nil {
		t.Fatal(err)
	}
}

func fieldMessages(p *problem.Problem) []string {
	var out []string
	for _, f := range p.Errors {
		out = append(out, f.Message)
	}
	return out
}

func TestBuildOptionsConversion(t *testing.T) {
	got := buildOptionsOf(api.ServerBuildOptions{GSSAPI: true, PAM: true, JIT: true})
	if got != (instance.BuildOptions{GSSAPI: true, PAM: true, JIT: true}) {
		t.Fatalf("%+v", got)
	}
}
