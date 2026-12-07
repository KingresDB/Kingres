// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// fakeNotary answers like internal/ledgernotary does, with fixed data; it records what reached it.
type fakeNotary struct {
	fail     error
	settings api.LedgerNotarySettingsUpdate
}

func (f *fakeNotary) Get(context.Context) (api.LedgerNotary, error) {
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	return api.LedgerNotary{Enabled: true, Configured: true,
		Node:          &api.LedgerNotaryNode{ChainID: "kingres-notary", Height: 120, ValidatorAddress: "AB12", VotingPower: 10},
		NodeCheckedAt: &at, Supervisor: &api.LedgerNotarySupervisor{Running: true, Since: &at, Restarts: 1, LastExit: "exit status 2", LastExitAt: &at},
		Logs: []api.LedgerNotaryLog{{Database: "shop", Origin: "ledger.example/a/00", Size: 9, RegisteredSize: 9, Phase: "current", LastSubmitAt: &at, ProofSize: 9, ProofAt: &at},
			{Database: "crm", Origin: "ledger.example/a/01", Size: 4, Phase: "notRegistered", LastError: "the notary has no log with this origin"}},
		Statement: "text"}, f.fail
}

func (f *fakeNotary) UpdateSettings(_ context.Context, in api.LedgerNotarySettingsUpdate) (api.LedgerNotarySettings, error) {
	f.settings = in
	return api.LedgerNotarySettings{Enabled: in.Enabled != nil && *in.Enabled}, f.fail
}

func TestLedgerNotaryOperationsMatchTheContractTheRolesAndTheLeaderRule(t *testing.T) {
	fake := &fakeNotary{}
	e := newEnv(t, func(d *Deps) { d.LedgerNotary = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, admin, ops := e.token(auth.RoleReadonly), e.token(auth.RoleAdmin), e.token(auth.RoleOps)
	for _, c := range []struct {
		op, method, path string
		body             any
		bearer           string
	}{
		{"getLedgerNotary", "GET", "/api/v1/ledger/notary", nil, ro},
		{"updateLedgerNotarySettings", "PUT", "/api/v1/ledger/notary-settings", map[string]any{"enabled": true}, admin},
	} {
		w := e.do(req{method: c.method, path: c.path, body: c.body, bearer: c.bearer})
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if err := chk.validateResponse(c.op, "200", w.Body.Bytes()); err != nil {
			t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
		}
		if !forwardsToLeader(operationOf(t, c.op)) {
			t.Errorf("%s is not run by the leader", c.op)
		}
		if c.bearer != ro {
			wantProblem(t, e.do(req{method: c.method, path: c.path, body: c.body, bearer: ro}), 403, "forbidden")
			wantProblem(t, e.do(req{method: c.method, path: c.path, body: c.body, bearer: ops}), 403, "forbidden")
		}
	}
	if fake.settings.Enabled == nil || !*fake.settings.Enabled {
		t.Errorf("what reached the service: %+v", fake.settings)
	}
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/ledger/notary-settings", body: map[string]any{"enabled": true, "extra": 1}, bearer: admin}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/ledger/notary-settings", body: map[string]any{"enabled": "yes"}, bearer: admin}), 400, "bad_request")
	// the problems of the service reach the client as they are, and an error of the store is a 503 without its text
	fake.fail = problem.New(problem.ServiceUnavailable, "This server is no longer the manager leader; try again.")
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/ledger/notary-settings", body: map[string]any{"enabled": false}, bearer: admin}), 503, "service_unavailable")
	fake.fail = errors.New("pg: connection refused at /secret/path")
	w := e.do(req{method: "GET", path: "/api/v1/ledger/notary", bearer: ro})
	wantProblem(t, w, 503, "service_unavailable")
	if contains(w.Body.String(), "secret") {
		t.Errorf("the text of the error leaked: %s", w.Body.String())
	}
	// a server without the service answers that it is not supported
	e2 := newEnv(t)
	e2.initialize()
	wantProblem(t, e2.do(req{method: "GET", path: "/api/v1/ledger/notary", bearer: e2.token(auth.RoleReadonly)}), 422, "unsupported_operation")
}

// Policy is the value of the member notary_policy; a fixed one, or the error the test sets.
func (f *fakeNotary) Policy(context.Context) (map[string]any, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	return map[string]any{"chain_id": "kingres-notary", "validators": []any{map[string]any{"pub_key": "AAAA", "power": 10}}, "pinned_at": "2026-12-03T10:00:00Z",
		"trust_period": "720h0m0s", "max_notary_age": "24h0m0s", "independent_of_log_operator": false}, nil
}
