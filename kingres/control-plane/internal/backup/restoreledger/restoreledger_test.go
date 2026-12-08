// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreledger

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeSource struct {
	chains []Chain
	err    error
}

func (f fakeSource) Chains(context.Context) ([]Chain, error) { return f.chains, f.err }

func TestAChainThatLostEntriesNeedsTheAcknowledgement(t *testing.T) {
	rep := Build([]Chain{
		{Database: "shop", GroupID: 2, PublishedSize: 120, ChainSize: 100},
		{Database: "shop", GroupID: 1, PublishedSize: 50, ChainSize: 50},
		{Database: "audit", GroupID: 1, PublishedSize: 10, ChainSize: 10, Diverged: true},
	})
	if len(rep.Chains) != 3 || rep.Chains[0].Database != "audit" || rep.Chains[1].GroupID != 1 || rep.Chains[2].GroupID != 2 {
		t.Fatalf("the chains are not in the order of database and group: %+v", rep.Chains)
	}
	if rep.Chains[2].Lost != 20 || rep.Chains[2].Acknowledge == "" {
		t.Fatalf("the chain of group 2 lost 20 entries and needs the acknowledgement: %+v", rep.Chains[2])
	}
	if rep.Chains[1].Lost != 0 || rep.Chains[1].Acknowledge != "" {
		t.Fatalf("a chain that is as long as its log needs none: %+v", rep.Chains[1])
	}
	if !rep.Chains[0].Diverged || rep.Chains[0].Acknowledge == "" {
		t.Fatalf("a chain that the publisher stopped signing needs one: %+v", rep.Chains[0])
	}
	if len(rep.Open) != 2 || !strings.Contains(rep.Open[1], "/databases/shop/ledger/chains/2/acknowledge") || !strings.Contains(rep.Open[1], "20 entries") {
		t.Fatalf("open lines: %v", rep.Open)
	}
}

func TestAChainThatWasNeverPublishedAndALongerChainNeedNothing(t *testing.T) {
	rep := Build([]Chain{{Database: "a", GroupID: 1, PublishedSize: 0, ChainSize: 7}, {Database: "b", GroupID: 1, PublishedSize: 5, ChainSize: 9}})
	if len(rep.Open) != 0 || len(rep.Lines()) != 0 {
		t.Fatalf("nothing is open: %v", rep.Open)
	}
	if rep.Chains[0].Lost != 0 || rep.Chains[1].Lost != 0 {
		t.Fatalf("lost is never negative: %+v", rep.Chains)
	}
}

func TestAnUnreadableLedgerIsSaidAndNeverGuessed(t *testing.T) {
	rep := Read(context.Background(), fakeSource{err: errors.New("the system database is down")})
	if rep.Unreadable == "" || len(rep.Chains) != 0 || rep.Chains == nil {
		t.Fatalf("the failure is kept in the report: %+v", rep)
	}
	l := rep.Lines()
	if len(l) != 1 || !strings.Contains(l[0], "the system database is down") {
		t.Fatalf("lines: %v", l)
	}
}

func TestBuildDoesNotChangeItsInput(t *testing.T) {
	in := []Chain{{Database: "z", GroupID: 2}, {Database: "a", GroupID: 1}}
	Build(in)
	if in[0].Database != "z" {
		t.Fatal("the input was sorted in place")
	}
}
