// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"slices"
	"testing"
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
