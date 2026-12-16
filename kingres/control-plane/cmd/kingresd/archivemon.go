// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archmon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/leader"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
)

// archiveMonitorInterval is how often a server looks at its archive and its summarizer.
const archiveMonitorInterval = time.Minute

// mapAlerts keeps the alerts of the archive monitor in the system database, and only on the server that runs the primary of the map group: another server cannot write
// there, so it keeps the local alarm file and the journal, and the alerts of its instances appear when the report call between servers is added with the operations of
// the feature. It never makes a pass fail.
type mapAlerts struct {
	svc *cluster.Service
}

func (a mapAlerts) here() bool {
	li, ok := a.svc.PrimaryOf(0)
	return ok && li.Role.Group == 0
}

func (a mapAlerts) sys(ctx context.Context, f func(c *pgx.Conn) error) error {
	c, err := a.svc.SystemConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return f(c)
}

func (a mapAlerts) Open(ctx context.Context, kinds []string) ([]partsched.OpenAlert, error) {
	if !a.here() {
		return nil, nil
	}
	return sysAlerts{sys: a.sys}.Open(ctx, kinds)
}

func (a mapAlerts) Raise(ctx context.Context, kind, severity, subject, message string) error {
	if !a.here() {
		return nil
	}
	return sysAlerts{sys: a.sys}.Raise(ctx, kind, severity, subject, message)
}

func (a mapAlerts) Clear(ctx context.Context, kind, subject string) error {
	if !a.here() {
		return nil
	}
	return sysAlerts{sys: a.sys}.Clear(ctx, kind, subject)
}

// startArchiveMonitor runs the archive monitor of this server (design 9.4): it keeps summarize_wal on only in the primary of a group, measures the archive, raises the
// alerts, writes the local alarm and, where the administrator allowed it, takes the automatic exit. It runs as long as an instance has the backup block; where backup was
// never switched on it finds no block and does nothing. It does not need the system database: the settings of the last good reading are used when it cannot be read.
func startArchiveMonitor(ctx context.Context, wg *sync.WaitGroup, svc *cluster.Service, dataDir, host string, auditFn func(context.Context, audit.Event), log *slog.Logger, send func(context.Context, archmon.Snapshot) error) {
	m := svc.Manager()
	if m == nil {
		return
	}
	alerts := mapAlerts{svc: svc}
	var mu sync.Mutex
	last := settings.Defaults()
	loadSettings := func(ctx context.Context) (settings.Settings, error) {
		mu.Lock()
		defer mu.Unlock()
		if !alerts.here() {
			return last, nil
		}
		err := alerts.sys(ctx, func(c *pgx.Conn) error {
			s, err := catalog.LoadSettings(ctx, c)
			if err == nil {
				last = s
			}
			return err
		})
		if err != nil {
			log.Debug("the backup settings could not be read, the last ones are used", "error", err)
		}
		return last, nil
	}
	mon := &archmon.Monitor{Host: host, DataDir: dataDir, Instances: m, IDs: m.IDs, Settings: loadSettings, Alerts: alerts, Log: log.With("component", "archive-monitor"),
		Reader: &archmon.PGReader{Connect: func(ctx context.Context, id int) (archmon.Querier, func(), error) {
			if up, err := m.Running(ctx, id); err != nil || !up {
				return nil, nil, archmon.ErrNotRunning
			}
			c, err := svc.InstanceConn(ctx, id, "postgres")
			if err != nil {
				return nil, nil, err
			}
			return c, func() { _ = c.Close(context.WithoutCancel(ctx)) }, nil
		}}}
	reconcile := func(ctx context.Context) {
		if !alerts.here() {
			return
		}
		if p, _, err := abandon.Pending(dataDir); err != nil || len(p) == 0 {
			return
		}
		err := alerts.sys(ctx, func(c *pgx.Conn) error {
			repos, err := catalog.ListRepositories(ctx, c)
			if err != nil || len(repos) == 0 {
				return err
			}
			h := &abandon.Handler{DB: c, RepositoryID: repos[0].ID, Alerts: alerts, Host: host, Audit: func(ctx context.Context, e abandon.Entry) error {
				action := "abandonBackupArchiveLocal"
				auditFn(ctx, audit.Event{Actor: e.Actor, Source: "system", Action: action, ResourceType: "instance", ResourceID: strconv.Itoa(e.Instance), Outcome: audit.OutcomeSuccess,
					Details: map[string]any{"kind": e.Kind, "reason": e.Reason, "auto": e.Auto, "at": e.At}})
				return nil
			}}
			_, err = h.Reconcile(ctx, dataDir)
			return err
		})
		if err != nil {
			log.Warn("the journal of the archive exits could not be handled yet", "error", err)
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(archiveMonitorInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			pctx, cancel := context.WithTimeout(ctx, archiveMonitorInterval)
			rep, err := mon.Pass(pctx)
			if err != nil {
				log.Warn("the archive monitor pass failed", "error", err)
			}
			for _, e := range rep.Errors {
				log.Debug("the archive monitor", "error", e)
			}
			reconcile(pctx)
			// what the pass found goes to the leader, which keeps the alerts of the servers that cannot write the system database and the readings the card is made from; the
			// leader itself keeps its own reading (its alerts were raised by the pass)
			snap := archmon.SnapshotOf(host, m.IDs(), rep)
			switch {
			case alerts.here():
				if err := alerts.sys(pctx, func(c *pgx.Conn) error { return catalog.SaveReading(pctx, c, host, time.Now(), snap.Items()) }); err != nil {
					log.Debug("the restart reading could not be kept", "error", err)
				}
			case send != nil:
				if err := send(pctx, snap); err != nil {
					log.Debug("the report to the leader failed; the next pass sends it again", "error", err)
				}
			}
			cancel()
		}
	}()
}

// newBackupService makes the service of the Backup operations that read the catalogue and change the settings and the repositories. It works on the system database of
// this server (the primary of the map group when it runs here, the local copy otherwise: a read on another server reads what replication gave it, and the operations
// that change something are forwarded to the manager leader before they reach it).
// KINGRES_BACKUP_HELPER names another path of the archive helper (a development and test setting: the cluster tests run kingresd from a build directory, where the
// package path does not exist); empty means the path of the package.
func newBackupService(svc *cluster.Service, node *setup.Manager, dataDir, binDir string, creds repocreds.Source) *service.Service {
	return &service.Service{
		Sys: func(ctx context.Context, f func(c *pgx.Conn) error) error {
			c, err := svc.SystemConn(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
			return f(c)
		},
		Engine:    native.New(native.Options{Helper: os.Getenv("KINGRES_BACKUP_HELPER"), DataDir: dataDir, BinDir: binDir, ScratchRoot: filepath.Join(dataDir, "restore-scratch"), Creds: creds}),
		ClusterID: func() string { return node.Snapshot().ClusterID },
		DataDir:   dataDir,
		Source:    creds,
		Live:      liveNames{open: func(ctx context.Context, database string) (liveConn, error) { return svc.ServiceConn(ctx, database) }},
		Distributed: func(ctx context.Context, database string) ([]string, error) {
			return distributedTablesOf(ctx, svc, database)
		},
	}
}

// distributedTablesOf lists every distributed table of a database as this server sees it, "schema.table", sorted: the one source of the plan and the start of a restore.
// A database that is gone, or that has no kingres.dist_table, has none; any other failure is an error, so a plan that cannot read does not say "none".
func distributedTablesOf(ctx context.Context, svc *cluster.Service, database string) ([]string, error) {
	c, err := svc.ServiceConn(ctx, database)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "3D000" { // invalid_catalog_name: the database does not exist
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var has bool
	if err := c.QueryRow(ctx, `SELECT to_regclass('kingres.dist_table') IS NOT NULL`).Scan(&has); err != nil {
		return nil, err
	}
	if !has {
		return nil, nil
	}
	rows, err := c.Query(ctx, `SELECT n.nspname || '.' || k.relname FROM kingres.dist_table dt JOIN pg_catalog.pg_class k ON k.oid = dt.relid::pg_catalog.oid
		JOIN pg_catalog.pg_namespace n ON n.oid = k.relnamespace ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// newArchiveReceiver is the leader's side of the report of the archive monitors of the other servers.
func newArchiveReceiver(svc *cluster.Service) *archmon.Receiver {
	sys := func(ctx context.Context, f func(c *pgx.Conn) error) error {
		c, err := svc.SystemConn(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		return f(c)
	}
	return &archmon.Receiver{Alerts: sysAlerts{sys: sys}, Save: func(ctx context.Context, server string, at time.Time, items []restartcard.Item) error {
		return sys(ctx, func(c *pgx.Conn) error { return catalog.SaveReading(ctx, c, server, at, items) })
	}}
}

// archiveReportSender makes the call of a server that is not the leader: it sends the report to the manager leader.
func archiveReportSender(members *membership.Manager, leaders *leader.Resolver, self string) func(context.Context, archmon.Snapshot) error {
	if members == nil {
		return nil
	}
	return func(ctx context.Context, s archmon.Snapshot) error {
		id, err := leaders.Get(ctx)
		if err != nil || id == "" || id == self {
			return fmt.Errorf("the leader is not known (%v)", err)
		}
		return members.Client.Do(ctx, id, "POST", archmon.PathReport, s, nil)
	}
}
