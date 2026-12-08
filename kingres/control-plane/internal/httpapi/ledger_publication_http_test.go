// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// fakePublisher answers like internal/ledgerround does, with fixed data.
type fakePublisher struct {
	size       *int64
	page       store.Page
	db         string
	fail       error
	epochReq   api.LedgerAggregateEpochRequest
	abandonReq api.LedgerAggregateEpochAbandonRequest
	actor      string
}

func aggregate() api.LedgerAggregate {
	now := time.Now().UTC()
	return api.LedgerAggregate{
		LedgerAggregateSummary: api.LedgerAggregateSummary{Size: 2, Root: strings.Repeat("ab", 32), Checkpoint: "origin\n2\nAAAA\n\n- sig\n", GeneratedAt: now, Complete: false, UncoveredShardGroupIDs: []int32{1}},
		Members:                []api.LedgerAggregateMember{{ShardGroupID: 1, ChainID: strings.Repeat("cd", 32), Epoch: 1, Height: 4, BlockHash: strings.Repeat("ef", 32), LogRoot: strings.Repeat("01", 32), Flags: []string{"stale"}}},
		Anchors:                []api.DigestAnchor{}, Statement: "text",
	}
}

func (f *fakePublisher) Aggregate(_ context.Context, db string, size *int64) (api.LedgerAggregate, error) {
	f.db, f.size = db, size
	return aggregate(), f.fail
}

func (f *fakePublisher) Aggregates(_ context.Context, db string, p store.Page) (api.LedgerAggregatePage, error) {
	f.db, f.page = db, p
	next := "abc"
	return api.LedgerAggregatePage{Items: []api.LedgerAggregateSummary{aggregate().LedgerAggregateSummary}, NextCursor: &next}, f.fail
}

func (f *fakePublisher) Publication(context.Context) (api.LedgerPublication, error) {
	addr := "127.0.0.1:8443"
	now := time.Now().UTC()
	return api.LedgerPublication{Enabled: true, Listener: api.LedgerPublicationListener{Address: &addr, TLS: true, Running: true},
		Logs:             []api.LedgerPublicationLog{{Kind: "chain", Origin: "ledger.example.com/kingres/c/" + strings.Repeat("ab", 32) + "/e1", Size: 9, LastCheckpointAt: &now, State: "active"}},
		LastCheckpointAt: &now, Checks: map[string]any{}}, f.fail
}

func TestLedgerPublicationOperationsMatchTheContractAndAreAnsweredByTheLeader(t *testing.T) {
	fake := &fakePublisher{}
	e := newEnv(t, func(d *Deps) { d.LedgerPublication = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro := e.token(auth.RoleReadonly)
	for _, c := range []struct{ op, path string }{
		{"getLedgerPublication", "/api/v1/ledger/publication"},
		{"getLedgerAggregate", "/api/v1/databases/shop/ledger/aggregate"},
		{"listLedgerAggregates", "/api/v1/databases/shop/ledger/aggregates?limit=7&cursor=xyz"},
	} {
		w := e.do(req{method: "GET", path: c.path, bearer: ro})
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if err := chk.validateResponse(c.op, "200", w.Body.Bytes()); err != nil {
			t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
		}
		// the data is in the leader's system database: a follower forwards the read
		if !forwardsToLeader(operationOf(t, c.op)) {
			t.Errorf("%s is not forwarded to the leader", c.op)
		}
	}
	if fake.db != "shop" || fake.page.Limit != 7 || fake.page.Cursor != "xyz" {
		t.Errorf("the page that reached the service: %q %+v", fake.db, fake.page)
	}
	if w := e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/aggregate?size=5", bearer: ro}); w.Code != 200 || fake.size == nil || *fake.size != 5 {
		t.Errorf("size=5: %d %v", w.Code, fake.size)
	}
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/aggregate?size=0", bearer: ro}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/aggregate?size=abc", bearer: ro}), 400, "validation_failed")
	// nobody without a session reads it
	if w := e.do(req{method: "GET", path: "/api/v1/ledger/publication"}); w.Code != 401 {
		t.Errorf("without a token: %d", w.Code)
	}
	// the problems of the service pass through, and an internal error is hidden behind a fixed text
	fake.fail = problem.New(problem.LedgerNotPublished, "none yet")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/aggregate", bearer: ro}), 409, "ledger_not_published")
	fake.fail = problem.New(problem.NotFound, "No such database.")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/aggregates", bearer: ro}), 404, "not_found")
	fake.fail = errors.New("open /var/lib/kingres/secret: denied")
	w := e.do(req{method: "GET", path: "/api/v1/ledger/publication", bearer: ro})
	wantProblem(t, w, 503, "service_unavailable")
	if strings.Contains(w.Body.String(), "/var/lib") {
		t.Errorf("the answer names a path: %s", w.Body.String())
	}
}

func TestLedgerPublicationWithoutAServiceIsNotSupported(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	ro := e.token(auth.RoleReadonly)
	for _, p := range []string{"/api/v1/ledger/publication", "/api/v1/databases/shop/ledger/aggregate", "/api/v1/databases/shop/ledger/aggregates"} {
		wantProblem(t, e.do(req{method: "GET", path: p, bearer: ro}), 422, "unsupported_operation")
	}
}

func (f *fakePublisher) AggregateEpoch(_ context.Context, db string) (api.LedgerAggregateEpoch, error) {
	f.db = db
	return api.LedgerAggregateEpoch{Database: db, Epoch: 1, Origin: "ledger.example.com/kingres/a/" + strings.Repeat("ab", 32), NextEpoch: 2, NextOrigin: "ledger.example.com/kingres/a/" + strings.Repeat("cd", 32), Witnessed: true}, f.fail
}

func (f *fakePublisher) StartAggregateEpochRequest(_ context.Context, db, actor string, in api.LedgerAggregateEpochRequest) (api.LedgerAggregateEpochResult, error) {
	f.db, f.epochReq, f.actor = db, in, actor
	size, root := int64(7), strings.Repeat("ef", 32)
	v, _ := f.AggregateEpoch(context.Background(), db)
	v.ClosingSize, v.ClosingRoot = &size, &root
	return api.LedgerAggregateEpochResult{LedgerAggregateEpoch: v, Accepted: []string{"w1"}, Behind: []string{}, Resent: []string{}}, f.fail
}

func TestTheAggregateEpochOperationsMatchTheContract(t *testing.T) {
	fake := &fakePublisher{}
	e := newEnv(t, func(d *Deps) { d.LedgerPublication = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, admin := e.token(auth.RoleReadonly), e.token(auth.RoleAdmin)
	w := e.do(req{method: "GET", path: "/api/v1/databases/shop/ledger/aggregate-epoch", bearer: ro})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("getLedgerAggregateEpoch", "200", w.Body.Bytes()); err != nil {
		t.Errorf("%v\n%s", err, w.Body.String())
	}
	if !forwardsToLeader(operationOf(t, "getLedgerAggregateEpoch")) || !forwardsToLeader(operationOf(t, "startLedgerAggregateEpoch")) {
		t.Error("both are run by the leader")
	}
	body := map[string]any{"kind": "restore", "reason": "restored", "confirm": "shop"}
	// a reader does not start an epoch
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch", body: body, bearer: ro}), 403, "forbidden")
	w = e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch", body: body, bearer: admin})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("startLedgerAggregateEpoch", "200", w.Body.Bytes()); err != nil {
		t.Errorf("%v\n%s", err, w.Body.String())
	}
	if fake.epochReq.Kind != "restore" || fake.epochReq.Confirm != "shop" || fake.actor == "" || fake.db != "shop" {
		t.Errorf("%+v %q", fake.epochReq, fake.actor)
	}
	head := "5:" + strings.Repeat("ab", 32)
	if w := e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch", body: map[string]any{"kind": "restore", "reason": "r", "confirm": "shop", "confirmHead": head}, bearer: admin}); w.Code != 200 || fake.epochReq.ConfirmHead != head {
		t.Errorf("confirmHead: %d %+v", w.Code, fake.epochReq)
	}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch", body: map[string]any{"kind": "restore", "reason": "r", "confirm": "shop", "x": 1}, bearer: admin}), 400, "validation_failed")
	fake.fail = problem.New(problem.LedgerEpochRefused, "no witness accepted. Nothing was changed.")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch", body: body, bearer: admin}), 409, "ledger_epoch_refused")
}

func (f *fakePublisher) AbandonAggregateEpochRequest(_ context.Context, db, actor string, in api.LedgerAggregateEpochAbandonRequest) (api.LedgerAggregateEpoch, error) {
	f.db, f.actor = db, actor
	f.abandonReq = in
	v, _ := f.AggregateEpoch(context.Background(), db)
	return v, f.fail
}

func (f *fakePublisher) ResendAggregateEpochRequest(_ context.Context, db string) (api.LedgerAggregateEpochResult, error) {
	f.db = db
	v, _ := f.AggregateEpoch(context.Background(), db)
	return api.LedgerAggregateEpochResult{LedgerAggregateEpoch: v, Accepted: []string{}, Behind: []string{"w2"}, Resent: []string{"w1"}}, f.fail
}

// N13: the abandon and resend operations, and the frozen members of the epoch view, follow the contract.
func TestTheAbandonAndResendOperationsMatchTheContract(t *testing.T) {
	fake := &fakePublisher{}
	e := newEnv(t, func(d *Deps) { d.LedgerPublication = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, admin := e.token(auth.RoleReadonly), e.token(auth.RoleAdmin)
	for _, id := range []string{"abandonLedgerAggregateEpochStart", "resendLedgerAggregateEpochClosing"} {
		if !forwardsToLeader(operationOf(t, id)) {
			t.Errorf("%s is run by the leader", id)
		}
	}
	body := map[string]any{"reason": "the successor was not declared", "confirm": "shop"}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch/abandon", body: body, bearer: ro}), 403, "forbidden")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch/resend", bearer: ro}), 403, "forbidden")
	w := e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch/abandon", body: body, bearer: admin})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("abandonLedgerAggregateEpochStart", "200", w.Body.Bytes()); err != nil {
		t.Errorf("%v\n%s", err, w.Body.String())
	}
	if fake.abandonReq.Confirm != "shop" || fake.abandonReq.Reason == "" {
		t.Errorf("%+v", fake.abandonReq)
	}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch/abandon", body: map[string]any{"reason": "r", "confirm": "shop", "x": 1}, bearer: admin}), 400, "validation_failed")
	w = e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch/resend", bearer: admin})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("resendLedgerAggregateEpochClosing", "200", w.Body.Bytes()); err != nil {
		t.Errorf("%v\n%s", err, w.Body.String())
	}
	fake.fail = problem.New(problem.LedgerEpochRefused, "a witness recorded it. Nothing was changed.")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/databases/shop/ledger/aggregate-epoch/abandon", body: body, bearer: admin}), 409, "ledger_epoch_refused")
}
