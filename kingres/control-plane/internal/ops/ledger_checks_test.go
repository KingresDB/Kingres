// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

func item(size int64, target int64, result string) api.LedgerAnchorCheckItem {
	id, tg := size*10+target, target
	return api.LedgerAnchorCheckItem{AnchorID: &id, TargetID: &tg, AggregateSize: size, Result: result}
}

// N5: a record that stays incomplete (an expired lock) must not switch off what the others verified.
func TestVerifiedPartKeepsTheRecordsThatVerifiedBelowTheFirstThatDidNot(t *testing.T) {
	items := []api.LedgerAnchorCheckItem{item(9, 1, api.CheckOK), item(7, 1, api.CheckIncomplete), item(5, 1, api.CheckOK), item(3, 2, api.CheckOK)}
	since, prev := verifiedPart(items)
	if since != 6 || prev[1] != 9 || prev[2] != 3 {
		t.Errorf("since %d, previous %v", since, prev)
	}
	since, prev = verifiedPart([]api.LedgerAnchorCheckItem{item(9, 1, api.CheckOK), item(4, 1, api.CheckOK)})
	if since != 9 || prev[1] != 9 {
		t.Errorf("all ok: since %d, previous %v", since, prev)
	}
	if s, p := verifiedPart(nil); s != 0 || len(p) != 0 {
		t.Errorf("%d %v", s, p)
	}
}

func TestTheSummaryOfATruncatedCheckSaysSo(t *testing.T) {
	s := anchorsSummary(api.LedgerAnchorsCheck{Truncated: true, Items: []api.LedgerAnchorCheckItem{item(1, 1, api.CheckOK)}}, api.CheckIncomplete)
	if !strings.Contains(s, "only the newest were checked") {
		t.Error(s)
	}
}

type noReports struct{ ledgerreport.Store }

func (noReports) List(context.Context, ledgerreport.Filter) ([]api.LedgerCheckReport, error) {
	return nil, nil
}

// A database with no stored report lists an empty array, not null.
func TestAnEmptyListOfCheckReportsIsAnArrayNotNull(t *testing.T) {
	o := &Ops{LedgerReports: noReports{}}
	page, err := o.ListCheckReports(context.Background(), "shop", "", 0, store.Page{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(page)
	if !strings.Contains(string(b), `"items":[]`) {
		t.Fatalf("%s", b)
	}
}
