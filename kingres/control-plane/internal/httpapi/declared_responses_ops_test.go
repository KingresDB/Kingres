// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"slices"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
)

// Statuses that a handler answers and that the contract has to declare for the operation: each row was found by reading the handler against the contract.
func TestAnsweredStatusesAreDeclared(t *testing.T) {
	doc := loadSpec(t)
	byID := map[string][]string{}
	for _, op := range doc.Operations {
		byID[op.ID] = op.Responses
	}
	for _, c := range []struct {
		op     string
		status string
		why    string
	}{
		{"getLedgerBundle", "410", "a bundle older than 24 hours answers 410 (handlers_ledger_client.go)"},
		{"getCaEscrow", "409", "a server without its internal API answers 409 internal_api_disabled (needMembers, handlers_members.go)"},
	} {
		got, ok := byID[c.op]
		if !ok {
			t.Errorf("%s is not an operation of the contract", c.op)
			continue
		}
		if !slices.Contains(got, c.status) {
			t.Errorf("%s answers %s (%s) but declares %v", c.op, c.status, c.why, got)
		}
	}
}

// A server that runs without its internal API holds no escrow of the CA key: the read says so with the 409 that the contract declares.
func TestCaEscrowReadOfAServerWithoutItsInternalAPI(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.InternalAPIDisabled = true })
	e.initialize()
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/certificate-authority/escrow", bearer: e.token(auth.RoleAdmin)}), http.StatusConflict, "internal_api_disabled")
}

// A status that no code path of the operation can answer is not declared: a client would write a branch for it that never runs.
func TestUnreachableStatusesAreNotDeclared(t *testing.T) {
	doc := loadSpec(t)
	for _, c := range []struct{ op, status, why string }{
		{"listLiveTransfers", "422", "the handler reads no parameter and no body, and its errors are 403, 404 and 503"},
		{"getLiveTransfer", "422", "a malformed transferId is a 404, and the service answers 404, 403 or 503"},
	} {
		for _, op := range doc.Operations {
			if op.ID == c.op && slices.Contains(op.Responses, c.status) {
				t.Errorf("%s declares %s: %s", c.op, c.status, c.why)
			}
		}
	}
}
