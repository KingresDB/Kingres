// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerwitness"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// newLedgerWitness builds the witnessing of the aggregate checkpoints (design phase8-multinode-ledger.md 5.1, increment L-3): the service with its job
// on the scheduler. The store is the one that the publication reads the cosignatures from (pub.Cosignatures is set by the caller from the same store).
// The alerts go through the same function as those of the signing keys and of the anchoring.
func newLedgerWitness(st ledgerwitness.Store, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, sched *scheduler.Scheduler, pub ledgerpub.Store,
	log *slog.Logger, alert func(ctx context.Context, kind, severity, subject, message string, raise bool)) (*ledgerwitness.Service, error) {
	svc, err := ledgerwitness.New(ledgerwitness.Config{
		Store: st, Pub: pub, Term: sched.Term, Log: log.With("component", "ledger-witness"), Alert: alert,
		// off by default: an admin cannot point the leader at a loopback, private or link-local address; a deployment whose witnesses are on
		// such addresses (a test, a witness in the same network) sets the variable
		AllowPrivate: os.Getenv("KINGRES_LEDGER_WITNESS_ALLOW_PRIVATE") == "1",
		OpenAlerts: func(ctx context.Context) ([]ledgerwitness.OpenAlert, error) {
			var out []ledgerwitness.OpenAlert
			err := sys(ctx, func(c *pgx.Conn) error {
				rows, err := c.Query(ctx, `SELECT kind, subject, severity FROM kingres_cp.alert WHERE cleared_at IS NULL AND kind = ANY($1)`, ledgerwitness.Kinds)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var a ledgerwitness.OpenAlert
					if err := rows.Scan(&a.Kind, &a.Subject, &a.Severity); err != nil {
						return err
					}
					out = append(out, a)
				}
				return rows.Err()
			})
			return out, err
		},
	})
	if err != nil {
		return nil, err
	}
	for _, j := range svc.Jobs() {
		if err := sched.Add(j); err != nil {
			return nil, err
		}
	}
	return svc, nil
}
