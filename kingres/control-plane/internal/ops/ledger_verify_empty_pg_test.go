// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A verification of a ledger that has no block is refused when it is asked for, with 409 conflict, as the digest of an empty ledger is: nothing is started that would fail
// at its first step, because a task that ends done must have made a record and an empty ledger can give none.
func TestIntegrationVerifyingAnEmptyLedgerIsRefusedAtTheRequest(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, `CREATE DATABASE shop`); err != nil {
		t.Fatal(err)
	}
	c := in.Connect(t, "shop")
	if _, err := c.Exec(ctx, `CREATE EXTENSION kingres_ledger`); err != nil {
		t.Fatal(err)
	}
	var blocks int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM kingres.ledger_blocks`).Scan(&blocks); err != nil || blocks != 0 {
		t.Fatalf("the ledger is not empty: %d %v", blocks, err)
	}
	for _, scope := range []string{"", "full", "sinceLastVerified"} {
		_, err := o.PrepareVerification(ctx, "shop", api.LedgerVerifyRequest{Scope: scope})
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.Conflict || p.Detail != "The ledger is empty: there is nothing to verify." {
			t.Errorf("scope %q: %v", scope, err)
		}
	}
}
