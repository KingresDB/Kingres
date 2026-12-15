// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
)

// The alert systemMigrationPending (issue 87, severity critical, subject "server:<id>"): the migration watch of the cluster service could not migrate the system database of
// this server for three minutes, so tables of the newer version are missing there. It is cleared by the report that the passes work again.

const alertSystemMigrationPending = "systemMigrationPending"

func systemMigrationMessage(host string, since time.Time, err error) string {
	msg := "The system database of server " + host + " could not be migrated since " + since.UTC().Format("2006-01-02 15:04:05") + " UTC, so tables of the new version are missing there and the features that use them fail."
	if err != nil {
		msg += " Last error: " + err.Error() + "."
	}
	return msg + " kingresd keeps trying; if this stays, look at the log of the server and check that its system database is writable."
}

// reportSystemMigration is the report handler of the migration watch: it raises the alert when the passes are stuck and clears it when they work again.
func reportSystemMigration(sys alertSys, host string, log *slog.Logger) func(ctx context.Context, r cluster.MigrateReport) error {
	tries := 0
	return func(ctx context.Context, r cluster.MigrateReport) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		subject := "server:" + host
		if r.Stuck {
			log.Error("the system database could not be migrated for a long time", "since", r.Since.UTC().Format(time.RFC3339), "error", r.Err)
		}
		err := sys(ctx, func(c *pgx.Conn) error {
			if !r.Stuck {
				_, e := c.Exec(ctx, `UPDATE kingres_cp.alert SET cleared_at = now() WHERE kind = $1 AND subject = $2 AND cleared_at IS NULL`, alertSystemMigrationPending, subject)
				return e
			}
			_, e := c.Exec(ctx, `INSERT INTO kingres_cp.alert (severity, kind, subject, message, raised_at) VALUES ('critical', $1, $2, $3, now())
				ON CONFLICT (kind, subject) WHERE cleared_at IS NULL DO UPDATE SET message = $3`,
				alertSystemMigrationPending, subject, systemMigrationMessage(host, r.Since, r.Err))
			return e
		})
		if err != nil {
			tries++
			if tries == 1 || tries%12 == 0 {
				log.Warn("the alert about the system database migration could not be written; the watch tries again", "stuck", r.Stuck, "tries", tries, "error", err)
			}
			return err
		}
		tries = 0
		return nil
	}
}

var errSystemStandby = errors.New("the system database of this server is a standby (read-only), so the alert cannot be written here")

// systemAlertSys runs f on a writable connection to the system database of this server: the primary of the map group when this server runs it, else the home instance.
// ServiceConn is not used: it fails with the home instance (the instance that is down while it waits for its lease, issue 87) and a home instance that became a standby
// after a failover is read-only, so a critical alert written or cleared through it stayed open for ever (second review of 0.5.1, finding 1).
func systemAlertSys(svc *cluster.Service) alertSys {
	return func(ctx context.Context, f func(c *pgx.Conn) error) error {
		c, err := svc.SystemConn(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		var recovery bool
		if err := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&recovery); err != nil {
			return err
		}
		if recovery {
			return errSystemStandby
		}
		return f(c)
	}
}
