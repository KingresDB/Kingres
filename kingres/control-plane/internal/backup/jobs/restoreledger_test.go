// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreledger"
)

type ledgerHooksFake struct{ chains []restoreledger.Chain }

func (f ledgerHooksFake) Chains(context.Context) ([]restoreledger.Chain, error) { return f.chains, nil }

func TestTheLedgerPartOfAReportComesFromHooksThatCanReadTheChains(t *testing.T) {
	rep, lines := ledgerOf(context.Background(), ledgerHooksFake{chains: []restoreledger.Chain{{Database: "shop", GroupID: 1, PublishedSize: 9, ChainSize: 4}}})
	if rep == nil || len(rep.Chains) != 1 || rep.Chains[0].Lost != 5 || len(lines) != 1 {
		t.Fatalf("report %+v lines %v", rep, lines)
	}
	if rep, lines := ledgerOf(context.Background(), struct{}{}); rep != nil || lines != nil {
		t.Fatalf("hooks that cannot read the chains give no ledger part: %+v %v", rep, lines)
	}
	if rep, _ := ledgerOf(context.Background(), nil); rep != nil {
		t.Fatal("nil hooks give no ledger part")
	}
}
