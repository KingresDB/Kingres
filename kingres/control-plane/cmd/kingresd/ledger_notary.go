// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgernotary"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// newLedgerNotary builds the notary side of the aggregate checkpoints (design phase8-multinode-ledger.md 5.2 and 26, increment L-8): the submitter with its
// job on the scheduler, the store it keeps the registration proofs in (the publication serves them: pub.NotaryProofs is set by the caller from the same
// store) and, when this server is configured to run a validator, the supervisor of the kingres-notary process. Without ledger-notary-api the
// service still exists: the switch and the status answer, and nothing is sent anywhere.
func newLedgerNotary(cfg config.Config, st ledgernotary.Store, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, sched *scheduler.Scheduler,
	pub ledgerpub.Store, log *slog.Logger, alert func(ctx context.Context, kind, severity, subject, message string, raise bool)) (*ledgernotary.Service, *ledgernotary.Supervisor, error) {
	var sup *ledgernotary.Supervisor
	var client func() *ledgernotary.Client
	if cfg.LedgerNotaryAPI != "" {
		base, err := ledgernotary.CheckBase(cfg.LedgerNotaryAPI)
		if err != nil {
			return nil, nil, err
		}
		c := &ledgernotary.Client{Base: base}
		client = func() *ledgernotary.Client { return c }
		if cfg.LedgerNotaryBinary != "" {
			if sup, err = ledgernotary.NewSupervisor(ledgernotary.SupervisorConfig{Binary: cfg.LedgerNotaryBinary, Home: cfg.LedgerNotaryHome, API: base,
				NoTrustPoint: cfg.LedgerNotaryNoTrustPoint, Log: log.With("component", "ledger-notary-process")}); err != nil {
				return nil, nil, err
			}
		}
	} else {
		client = func() *ledgernotary.Client { return nil }
	}
	svc, err := ledgernotary.New(ledgernotary.Config{
		Store: st, Pub: pub, Client: client, Supervisor: sup, Term: sched.Term, Log: log.With("component", "ledger-notary"), Alert: alert,
		OpenAlerts: func(ctx context.Context) ([]ledgernotary.OpenAlert, error) {
			var out []ledgernotary.OpenAlert
			err := sys(ctx, func(c *pgx.Conn) error {
				rows, err := c.Query(ctx, `SELECT kind, subject, severity FROM kingres_cp.alert WHERE cleared_at IS NULL AND kind = ANY($1)`, ledgernotary.Kinds)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var a ledgernotary.OpenAlert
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
		return nil, nil, err
	}
	for _, j := range svc.Jobs() {
		if err := sched.Add(j); err != nil {
			return nil, nil, err
		}
	}
	return svc, sup, nil
}
