// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance_test

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

var wideAccept = []instance.HBARule{
	{Type: "hostssl", Databases: []string{"all"}, Users: []string{"all"}, Address: "all", Method: "scram-sha-256"},
	{Type: "host", Databases: []string{"all"}, Users: []string{"all"}, Address: "all", Method: "scram-sha-256"},
}

// The reject of the requesting role comes after the node rules and the service role and before the administrator's accept, in both connection types.
func TestRejectRuleOrderAndShape(t *testing.T) {
	trust := instance.NodeTrust{Peers: []instance.NodePeer{{ServerID: "10.0.0.1", CIDRs: []string{"10.0.0.0/24"}}}}
	tr := instance.TransferRules{Revision: 1, Rules: []instance.TransferRule{instance.RejectTransferRule("kingres_transfer_7_ab12cd34", "alice")}}
	text, err := instance.RenderHBAFull(wideAccept, false, trust, tr)
	if err != nil {
		t.Fatal(err)
	}
	ssl, nossl := `hostssl   "kingres_transfer_7_ab12cd34" +"alice" all reject`, `hostnossl "kingres_transfer_7_ab12cd34" +"alice" all reject`
	at := func(s string) int { return strings.Index(text, s) }
	node, svc, a, b, admin := at("cert map=kingres_nodes"), at("local   all  kingresd"), at(ssl), at(nossl), at("scram-sha-256\nhost")
	if node < 0 || svc < 0 || a < 0 || b < 0 || admin < 0 || !(node < svc && svc < a && a < b) {
		t.Fatalf("order node %d service %d reject %d %d in\n%s", node, svc, a, b, text)
	}
	adminAt := strings.Index(text, "hostssl   all all all scram")
	if adminAt < 0 {
		adminAt = strings.Index(text, "hostssl all")
	}
	if adminAt >= 0 && adminAt < a {
		t.Errorf("an accept of the administrator comes before the reject:\n%s", text)
	}
	for _, c := range []struct{ typ, db, role string }{{"hostssl", "kingres_transfer_7_ab12cd34", "alice"}, {"host", "kingres_transfer_7_ab12cd34", "alice"}} {
		m, ok := instance.FirstMatch(text, c.typ, c.db, c.role, netip.MustParseAddr("192.0.2.9"))
		if !ok || m.Method != "reject" {
			t.Errorf("%+v: %+v %v", c, m, ok)
		}
	}
	// Another role, another database and a node from its network are not touched.
	if m, _ := instance.FirstMatch(text, "hostssl", "kingres_transfer_7_ab12cd34", "bob", netip.MustParseAddr("192.0.2.9")); m.Method == "reject" {
		t.Error("another role is rejected")
	}
	if m, _ := instance.FirstMatch(text, "hostssl", "shop", "alice", netip.MustParseAddr("192.0.2.9")); m.Method == "reject" {
		t.Error("another database is rejected")
	}
	if m, _ := instance.FirstMatch(text, "hostssl", "kingres_transfer_7_ab12cd34", "alice", netip.MustParseAddr("10.0.0.1")); m.Method == "reject" && !strings.Contains(m.Text, "cert") {
		t.Errorf("a node of the cluster is turned away by the reject: %+v", m)
	}
}

func TestRejectRuleValidation(t *testing.T) {
	check := func(r instance.TransferRule) error {
		return instance.TransferRules{Rules: []instance.TransferRule{r}}.Validate()
	}
	if err := check(instance.RejectTransferRule("kingres_transfer_7_ab12cd34", "alice")); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]instance.TransferRule{
		"role all":          instance.RejectTransferRule("d", "all"),
		"service role":      instance.RejectTransferRule("d", instance.ServiceRole),
		"empty role":        instance.RejectTransferRule("d", ""),
		"group role":        instance.RejectTransferRule("d", "+admins"),
		"file role":         instance.RejectTransferRule("d", "@file"),
		"role with comma":   instance.RejectTransferRule("d", "a,b"),
		"keyword database":  instance.RejectTransferRule("all", "alice"),
		"samerole database": instance.RejectTransferRule("samerole", "alice"),
		"database quote":    instance.RejectTransferRule(`a"b`, "alice"),
		"an address":        {Database: "d", Role: "alice", Reject: true, Address: "10.0.0.0/24"},
	} {
		if check(r) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// The record round trips through JSON with the flag.
	if _, err := instance.RenderHBAFull(nil, false, instance.NodeTrust{}, instance.TransferRules{Rules: []instance.TransferRule{instance.RejectTransferRule("d", "all")}}); err == nil {
		t.Error("an invalid reject rule was rendered")
	}
}
