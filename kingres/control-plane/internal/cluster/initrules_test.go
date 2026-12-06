// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

func initRule(typ, addr, method string) api.NetworkAccessRule {
	return api.NetworkAccessRule{Type: typ, Databases: []string{"all"}, Users: []string{"all"}, Address: addr, Method: method}
}

func initReqWith(t *testing.T, rules ...api.NetworkAccessRule) []FieldError {
	t.Helper()
	req := api.InitClusterRequest{ClusterName: "c", Admin: api.AdminAccount{Username: "admin", Password: "a-long-password-1"}, MemoryQuota: api.MemoryQuota{TotalMegabytes: 1024}, NetworkRules: rules}
	req.DataPaths.DataDirectory = t.TempDir()
	var out []FieldError
	for _, e := range ValidateInit(req, req.DataPaths.DataDirectory) {
		if strings.HasPrefix(e.Field, "/networkRules") {
			out = append(out, e)
		}
	}
	return out
}

// The rules of a setup request are narrow: hostssl, scram-sha-256 or cert, a network of at least /8 (IPv4) or /32 (IPv6).
func TestInitNetworkRulesAreNarrow(t *testing.T) {
	good := [][]api.NetworkAccessRule{
		nil,
		{initRule("hostssl", "10.244.0.0/16", "scram-sha-256")},
		{initRule("hostssl", "10.0.0.0/8", "cert"), initRule("hostssl", "fd00::/48", "scram-sha-256")},
	}
	for i, g := range good {
		if errs := initReqWith(t, g...); len(errs) > 0 {
			t.Errorf("good %d refused: %v", i, errs)
		}
	}
	bad := map[string]api.NetworkAccessRule{
		"plain host":  initRule("host", "10.0.0.0/16", "scram-sha-256"),
		"hostnossl":   initRule("hostnossl", "10.0.0.0/16", "scram-sha-256"),
		"reject":      initRule("hostssl", "10.0.0.0/16", "reject"),
		"ldap":        initRule("hostssl", "10.0.0.0/16", "ldap"),
		"all":         initRule("hostssl", "all", "scram-sha-256"),
		"whole net":   initRule("hostssl", "0.0.0.0/0", "scram-sha-256"),
		"slash 7":     initRule("hostssl", "10.0.0.0/7", "scram-sha-256"),
		"v6 whole":    initRule("hostssl", "::/0", "scram-sha-256"),
		"v6 slash 31": initRule("hostssl", "fd00::/31", "scram-sha-256"),
		"mapped":      initRule("hostssl", "::ffff:10.0.0.0/104", "scram-sha-256"),
		"not cidr":    initRule("hostssl", "10.0.0.1", "scram-sha-256"),
		"junk":        initRule("hostssl", "banana", "scram-sha-256"),
	}
	for name, r := range bad {
		if errs := initReqWith(t, r); len(errs) == 0 {
			t.Errorf("%s accepted", name)
		}
	}
	many := make([]api.NetworkAccessRule, maxInitNetworkRules+1)
	for i := range many {
		many[i] = initRule("hostssl", "10.0.0.0/16", "scram-sha-256")
	}
	if len(initReqWith(t, many...)) == 0 {
		t.Error("too many rules accepted")
	}
	opt := initRule("hostssl", "10.0.0.0/16", "scram-sha-256")
	opt.Options = &api.NetworkRuleOptions{}
	if len(initReqWith(t, opt)) == 0 {
		t.Error("options accepted")
	}
}

// The rules of the request come after the default ones, and the loopback rules stay first; with no request rule the set is the default.
func TestInitRulesOrderAndHBA(t *testing.T) {
	p := initParams{}
	if got := p.rules(); len(got) != len(defaultRules()) {
		t.Fatalf("default: %v", got)
	}
	p.NetworkRules = []api.NetworkAccessRule{initRule("hostssl", "10.244.0.0/16", "scram-sha-256")}
	got := p.rules()
	if len(got) != 3 || got[0].Address != "127.0.0.0/8" || got[2].Address != "10.244.0.0/16" {
		t.Fatalf("order: %v", got)
	}
	// defaultRules() must not be changed by the append.
	if len(defaultRules()) != 2 {
		t.Fatal("the default rules were changed")
	}
	hba, err := instance.RenderHBA(HBARules(got), false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hba, "hostssl") || !strings.Contains(hba, "10.244.0.0/16") {
		t.Errorf("hba:\n%s", hba)
	}
}

// L3, L4, L6: the IPv6 space of ::/8, host bits and a long comment are refused.
func TestInitNetworkRulesMoreRefusals(t *testing.T) {
	for name, addr := range map[string]string{"loopback": "::1/128", "mapped slash 96": "::ffff:0:0/96", "low v6": "::/32", "zero block": "0000:1::/32", "host bits v4": "10.1.2.3/16", "host bits v6": "fd00:1::1/48"} {
		if len(initReqWith(t, initRule("hostssl", addr, "scram-sha-256"))) == 0 {
			t.Errorf("%s (%s) accepted", name, addr)
		}
	}
	long := strings.Repeat("x", 201)
	r := initRule("hostssl", "10.0.0.0/16", "scram-sha-256")
	r.Comment = &long
	if len(initReqWith(t, r)) == 0 {
		t.Error("a 201 character comment is accepted")
	}
	ok := strings.Repeat("x", 200)
	r.Comment = &ok
	if errs := initReqWith(t, r); len(errs) != 0 {
		t.Errorf("200 characters refused: %v", errs)
	}
}
