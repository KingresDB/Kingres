// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance_test

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

var adminRules = []instance.HBARule{
	{Type: "hostssl", Databases: []string{"all"}, Users: []string{"all"}, Address: "all", Method: "reject"},
}

func oneRule() instance.TransferRules {
	return instance.TransferRules{Revision: 3, Rules: []instance.TransferRule{{Database: "shop", Role: "kingres_xfer_7", Address: "203.0.113.0/24"}}}
}

// With no transfer rule the text is the text that was written before this feature existed, byte for byte (rule R1: off means nothing).
func TestNoTransferRuleChangesNothing(t *testing.T) {
	trust := instance.NodeTrust{Peers: []instance.NodePeer{{ServerID: "10.0.0.1", CIDRs: []string{"10.0.0.0/24"}}}}
	want, err := instance.RenderHBAWithNodes(adminRules, true, trust)
	if err != nil {
		t.Fatal(err)
	}
	got, err := instance.RenderHBAFull(adminRules, true, trust, instance.TransferRules{})
	if err != nil || got != want {
		t.Errorf("text differs:\n%s\nwant\n%s\n%v", got, want, err)
	}
	if strings.Contains(got, "kingres_xfer") {
		t.Error("a transfer rule in a text of a cluster without transfers")
	}
}

// The rules of a transfer come after the rules of the nodes and of the service role and before the rules of the administrator, so a
// general reject of the administrator cannot stop a transfer that was started.
func TestTransferRulesComeBeforeTheAdministrator(t *testing.T) {
	trust := instance.NodeTrust{Peers: []instance.NodePeer{{ServerID: "10.0.0.1", CIDRs: []string{"10.0.0.0/24"}}}}
	text, err := instance.RenderHBAFull(adminRules, false, trust, oneRule())
	if err != nil {
		t.Fatal(err)
	}
	const rule = `hostssl   "shop" "kingres_xfer_7" 203.0.113.0/24 scram-sha-256`
	at := func(s string) int { return strings.Index(text, s) }
	node, svc, peer, tr, admin := at("cert map=kingres_nodes"), at("local   all  kingresd"), at("peer map="), at(rule), at("reject")
	if node < 0 || svc < 0 || peer < 0 || tr < 0 || admin < 0 || !(node < svc && svc < peer && peer < tr && tr < admin) {
		t.Errorf("order node %d, service %d, local %d, transfer %d, administrator %d in\n%s", node, svc, peer, tr, admin, text)
	}
	if strings.Count(text, "kingres_xfer_7") != 1 {
		t.Errorf("the rule is written once:\n%s", text)
	}
	// Under the administrator's reject the role of the transfer still logs in from the target and nobody else does.
	if m, ok := instance.AcceptsTransferRole(text, "shop", "kingres_xfer_7", netip.MustParseAddr("203.0.113.40")); !ok || !strings.Contains(m.Text, "kingres_xfer_7") {
		t.Errorf("the transfer rule does not decide: %+v %v", m, ok)
	}
	for _, c := range []struct{ db, role, addr string }{
		{"shop", "kingres_xfer_7", "198.51.100.5"},  // another network
		{"other", "kingres_xfer_7", "203.0.113.40"}, // another database
		{"shop", "kingres_xfer_8", "203.0.113.40"},  // another role
		{"shop", "app", "203.0.113.40"},
	} {
		if m, ok := instance.AcceptsTransferRole(text, c.db, c.role, netip.MustParseAddr(c.addr)); ok {
			t.Errorf("%+v is accepted by %+v", c, m)
		}
	}
}

func TestTransferRuleValidation(t *testing.T) {
	ok := func(r instance.TransferRule) error {
		return instance.TransferRules{Rules: []instance.TransferRule{r}}.Validate()
	}
	good := instance.TransferRule{Database: "shop", Role: "kingres_xfer_7", Address: "203.0.113.0/24"}
	if err := ok(good); err != nil {
		t.Fatalf("a good rule: %v", err)
	}
	for name, r := range map[string]instance.TransferRule{
		"role of a person":      {Database: "shop", Role: "alice", Address: "203.0.113.0/24"},
		"role with a comma":     {Database: "shop", Role: "kingres_xfer_7,postgres", Address: "203.0.113.0/24"},
		"keyword all":           {Database: "all", Role: "kingres_xfer_7", Address: "203.0.113.0/24"},
		"keyword replication":   {Database: "replication", Role: "kingres_xfer_7", Address: "203.0.113.0/24"},
		"keyword samerole":      {Database: "samerole", Role: "kingres_xfer_7", Address: "203.0.113.0/24"},
		"database with a quote": {Database: `a"b`, Role: "kingres_xfer_7", Address: "203.0.113.0/24"},
		"database with a comma": {Database: "a,b", Role: "kingres_xfer_7", Address: "203.0.113.0/24"},
		"database with a hash":  {Database: "a#b", Role: "kingres_xfer_7", Address: "203.0.113.0/24"},
		"no database":           {Role: "kingres_xfer_7", Address: "203.0.113.0/24"},
		"address all":           {Database: "shop", Role: "kingres_xfer_7", Address: "all"},
		"a host without a mask": {Database: "shop", Role: "kingres_xfer_7", Address: "203.0.113.5"},
		"a name":                {Database: "shop", Role: "kingres_xfer_7", Address: "target.example.org/24"},
		"IPv4 wider than 24":    {Database: "shop", Role: "kingres_xfer_7", Address: "203.0.0.0/16"},
		"IPv4 everything":       {Database: "shop", Role: "kingres_xfer_7", Address: "0.0.0.0/0"},
		"IPv6 wider than 64":    {Database: "shop", Role: "kingres_xfer_7", Address: "2001:db8::/48"},
		"IPv6 everything":       {Database: "shop", Role: "kingres_xfer_7", Address: "::/0"},
		"mapped IPv4 wide":      {Database: "shop", Role: "kingres_xfer_7", Address: "::ffff:203.0.0.0/104"},
	} {
		if err := ok(r); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// A narrow network is fine, a wide one only with the acknowledgement, and the acknowledgement does not open "all".
	for _, a := range []string{"203.0.113.5/32", "203.0.113.0/24", "2001:db8:1:2::/64", "2001:db8::1/128", "::ffff:203.0.113.0/120"} {
		if err := ok(instance.TransferRule{Database: "shop", Role: "kingres_xfer_7", Address: a}); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
	for _, a := range []string{"203.0.0.0/16", "2001:db8::/48"} {
		if err := ok(instance.TransferRule{Database: "shop", Role: "kingres_xfer_7", Address: a, Wide: true}); err != nil {
			t.Errorf("%s with the acknowledgement: %v", a, err)
		}
	}
	if err := ok(instance.TransferRule{Database: "shop", Role: "kingres_xfer_7", Address: "all", Wide: true}); err == nil {
		t.Error("the acknowledgement opened all")
	}
	// A rule that does not validate is never rendered, and a bad revision or too many rules is refused.
	if _, err := instance.RenderHBAFull(nil, false, instance.NodeTrust{}, instance.TransferRules{Rules: []instance.TransferRule{{Database: "all", Role: "kingres_xfer_7", Address: "10.0.0.0/24"}}}); err == nil {
		t.Error("an invalid transfer rule was rendered")
	}
	if err := (instance.TransferRules{Revision: -1}).Validate(); err == nil {
		t.Error("a negative revision")
	}
	many := instance.TransferRules{}
	for i := 0; i <= instance.MaxTransferRules; i++ {
		many.Rules = append(many.Rules, good)
	}
	if err := many.Validate(); err == nil {
		t.Error("too many rules")
	}
}

// A node rule of a peer's network comes first and asks for a certificate: a target in that network would be turned away, and the preview says so.
func TestThePreviewSeesWhatWouldTurnTheTargetAway(t *testing.T) {
	trust := instance.NodeTrust{Peers: []instance.NodePeer{{ServerID: "10.0.0.1", CIDRs: []string{"203.0.113.0/24"}}}}
	text, err := instance.RenderHBAFull(adminRules, false, trust, oneRule())
	if err != nil {
		t.Fatal(err)
	}
	m, ok := instance.AcceptsTransferRole(text, "shop", "kingres_xfer_7", netip.MustParseAddr("203.0.113.40"))
	if ok || m.Method != "cert" || !strings.Contains(m.Text, "kingres_nodes") {
		t.Errorf("a target in the network of a peer: %+v %v", m, ok)
	}
	// No rule at all is a refusal as well.
	empty, _ := instance.RenderHBAFull(nil, false, instance.NodeTrust{}, instance.TransferRules{})
	if _, ok := instance.AcceptsTransferRole(empty, "shop", "kingres_xfer_7", netip.MustParseAddr("203.0.113.40")); ok {
		t.Error("accepted although no rule matches")
	}
	// The line number is the one of the text.
	text2, _ := instance.RenderHBAFull(adminRules, false, instance.NodeTrust{}, oneRule())
	m, ok = instance.AcceptsTransferRole(text2, "shop", "kingres_xfer_7", netip.MustParseAddr("203.0.113.40"))
	if !ok || strings.Split(text2, "\n")[m.Line-1] != m.Text {
		t.Errorf("line %d: %+v", m.Line, m)
	}
	// The IPv4 form of an IPv6-mapped address meets the rule of its network.
	if _, ok := instance.AcceptsTransferRole(text2, "shop", "kingres_xfer_7", netip.MustParseAddr(fmt.Sprintf("::ffff:%s", "203.0.113.9"))); !ok {
		t.Error("a mapped address does not meet the rule of its network")
	}
}
