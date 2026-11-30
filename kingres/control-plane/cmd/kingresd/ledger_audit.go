// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"

	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgeranchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgeraudit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgersign"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// newLedgerChecks wires the check "anchors" of a verification and the scheduled audit of the publication (phase 18 task 1): the reports are stored in
// the system database, the anchoring service gets the stored checkpoints to compare with, and the audit job runs on the manager leader.
func newLedgerChecks(sys func(ctx context.Context, f func(c *pgx.Conn) error) error, sched *scheduler.Scheduler, pub ledgerpub.PGStore, src ledgerround.Source,
	keys *ledgersign.Service, anch *ledgeranchor.Service, dbs func(ctx context.Context) ([]string, error),
	alert func(ctx context.Context, kind, severity, subject, message string, raise bool), log *slog.Logger) (*ledgeraudit.Service, ledgerreport.Store, error) {
	reports := ledgerreport.PG{Sys: sys}
	anch.SetCheckSources(ledgeranchor.CheckSources{
		Checkpoint: func(ctx context.Context, origin string, size int64) ([]byte, bool, error) {
			l, err := pub.LogByOrigin(ctx, origin)
			if err != nil {
				if isNotFound(err) {
					return nil, false, nil
				}
				return nil, false, err
			}
			cp, err := pub.Checkpoint(ctx, l.ID, size)
			if err != nil {
				if isNotFound(err) {
					return nil, false, nil
				}
				return nil, false, err
			}
			return cp.Note, true, nil
		},
	})
	a, err := ledgeraudit.New(ledgeraudit.Config{
		Store: ledgeraudit.PGStore{Sys: sys}, Pub: pub, Source: src, Reports: reports, Databases: dbs, Term: sched.Term, Log: log.With("component", "ledger-audit"),
		Keys: func(ctx context.Context) ([]ledgerkeys.TrustKey, error) {
			pc, err := keys.Publication(ctx)
			if err != nil {
				return nil, err
			}
			if len(pc.Set) == 0 {
				return nil, nil
			}
			// the keys as the trust file lists them: with their standing (revoked, not before, the bound of a retired key)
			return ledgerkeys.TrustEntries(pc.Set, ledgerkeys.TrustOptions{})
		},
		DatabaseExists: func(ctx context.Context, db string) (bool, error) {
			var ok bool
			err := sys(ctx, func(c *pgx.Conn) error {
				return c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datname = $1)`, db).Scan(&ok)
			})
			return ok, err
		},
		PublishInterval: func(ctx context.Context) (time.Duration, error) {
			pc, err := keys.Publication(ctx)
			return pc.Interval, err
		},
		Alert: alert,
		OpenAlerts: func(ctx context.Context) ([]ledgeraudit.OpenAlert, error) {
			var out []ledgeraudit.OpenAlert
			err := sys(ctx, func(c *pgx.Conn) error {
				rows, err := c.Query(ctx, `SELECT kind, subject, severity FROM kingres_cp.alert WHERE cleared_at IS NULL AND kind = ANY($1)`,
					[]string{ledgeraudit.AlertAltered, ledgeraudit.AlertBehind, ledgeraudit.AlertUnreadable})
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var o ledgeraudit.OpenAlert
					if err := rows.Scan(&o.Kind, &o.Subject, &o.Severity); err != nil {
						return err
					}
					out = append(out, o)
				}
				return rows.Err()
			})
			return out, err
		},
	})
	if err != nil {
		return nil, nil, err
	}
	for _, j := range a.Jobs() {
		if err := sched.Add(j); err != nil {
			return nil, nil, err
		}
	}
	return a, reports, nil
}

func isNotFound(err error) bool { return errors.Is(err, ledgerpub.ErrNotFound) }

// anchorsCheck adapts the check of the anchoring service to the operation of ops.
func anchorsCheck(a *ledgeranchor.Service) func(ctx context.Context, db, scope string, sinceSize int64, previous map[int64]int64) (api.LedgerAnchorsCheck, error) {
	return func(ctx context.Context, db, scope string, sinceSize int64, previous map[int64]int64) (api.LedgerAnchorsCheck, error) {
		return a.CheckAnchors(ctx, db, ledgeranchor.CheckOptions{Scope: scope, SinceSize: sinceSize, Previous: previous})
	}
}
