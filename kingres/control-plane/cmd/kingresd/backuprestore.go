// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/clusterhooks"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/standby"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// wireRestore gives this server what the restore of an instance needs (design 14): the steps on the instances that run here, the call that reaches the other servers, and
// the hooks into the catalogue, the standby service and the backup of the cluster. It is called when the backup parts are made.
func (p *backupParts) wireRestore(svc *cluster.Service, eng *native.Engine, serverHost, dataDir, binDir string, taskEngine func() *task.Engine, leases *ha.Registry) {
	mgr := svc.Manager()
	host := &restoreinst.ManagerHost{Manager: mgr, StateDir: dataDir, Dial: func(ctx context.Context, id int) (*pgx.Conn, error) {
		mk, err := mgr.Managed(id)
		if err != nil {
			return nil, err
		}
		return svc.ServiceConnAt(ctx, id, mk.Port, "postgres")
	}}
	p.worker.Restore = &restoreinst.Server{Restorer: &restoreinst.Restorer{Engine: eng, Host: host}, Manager: mgr, DataDir: dataDir, Name: serverHost, BinDir: binDir,
		Locate: func(group int) ([]restoreinst.Located, error) { return locateGroup(mgr, group) }, AdoptDefaults: svc.AdoptSettings,
		Adopted: restoredClaim(func() any { return leases.Leases() })}
	p.tasks.Restore, p.tasks.Self = p.dispatcher, serverHost
	p.tasks.Hooks = &restoreHooks{svc: svc, parts: p}
	p.tasks.CancelTask = func(ctx context.Context, id int64) error {
		e := taskEngine()
		if e == nil {
			return jobs.ErrEngineNotRunning
		}
		return e.Cancel(ctx, id)
	}
}

// wireStandbys lets the restore make the standbys of a group again through the reconcile of the standby service, and waits for that task to end.
func (p *backupParts) wireStandbys(l *standby.Leader, taskEngine func() *task.Engine) {
	h, ok := p.tasks.Hooks.(*restoreHooks)
	if !ok || l == nil {
		return
	}
	h.rebuild = func(ctx context.Context, _ int) error {
		e := taskEngine()
		if e == nil {
			return jobs.ErrEngineNotRunning
		}
		t, err := l.ReconcileNow(ctx, e.Get)
		if err != nil || t == nil {
			return err
		}
		deadline := time.Now().Add(2 * time.Hour)
		for {
			cur, gerr := e.Get(ctx, t.ID)
			if gerr != nil {
				return gerr
			}
			switch cur.State {
			case task.Done:
				return nil
			case task.Failed:
				return fmt.Errorf("the reconcile of the standbys failed: %s", taskErrorText(cur))
			}
			if time.Now().After(deadline) {
				return errors.New("the standbys were not rebuilt within two hours")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(3 * time.Second):
			}
		}
	}
}

func taskErrorText(t task.Task) string {
	if t.Error != nil {
		return t.Error.Message
	}
	return "no reason was recorded"
}

// joinHook is the BackupJoin of the membership manager: the leader gives the server that joins the settings of the archive, and refuses it when it does not know the call.
func (p *backupParts) joinHook(svc *cluster.Service, dataDir string) func(ctx context.Context, server string) error {
	return func(ctx context.Context, server string) error {
		enabled := func(ctx context.Context) (bool, error) {
			var on bool
			err := p.tasks.Sys(ctx, func(c *pgx.Conn) error {
				var e error
				on, e = catalog.Enabled(ctx, c)
				return e
			})
			return on, err
		}
		if err := jobs.PutStateToJoiner(ctx, p.dispatcher, dataDir, server, enabled); err != nil {
			return err
		}
		// The secrets of the repositories (the access keys of a bucket, the key of an encrypted repository) are in the shared credential store: the leader brings the new
		// server level now, before its first instance is made there. A failure is not the end of the join (an archive command that cannot open its repository is tried
		// again by PostgreSQL); the store does the same pass every minute and when the servers change.
		if p.credsReconcile != nil {
			_ = p.credsReconcile(ctx)
		}
		return nil
	}
}

// locateGroup lists the instances of this server that serve a group, from their role files.
func locateGroup(mgr *instance.Manager, group int) ([]restoreinst.Located, error) {
	var out []restoreinst.Located
	for _, id := range mgr.IDs() {
		r, exists, err := mgr.RoleOf(id)
		if err != nil {
			return nil, fmt.Errorf("the role file of instance %d: %w", id, err)
		}
		if exists && int(r.Group) == group {
			out = append(out, restoreinst.Located{ID: id, Role: r.Role})
		}
	}
	return out, nil
}

// restoreHooks are the parts of an instance restore that touch the cluster rather than a server.
type restoreHooks struct {
	svc   *cluster.Service
	parts *backupParts
	// rebuild makes the standbys of a group again (nil: this server has no standby service).
	rebuild func(ctx context.Context, group int) error
	// cluster and hooks are what a restore of a cluster needs of the cluster (wireCluster; nil: this server cannot restore a cluster).
	cluster *restoreCluster
	hooks   *clusterhooks.Hooks
}

var _ jobs.RestoreHooks = (*restoreHooks)(nil)

// Claim calls kingres.promote_node on the map group's primary for the restored node until it answers "already" and says that nothing is left (design 13.2 step 10), in the
// system database and then in every other database that has the extension (each database has a catalog of its own, as in the failover of the map group, B6): the restored
// instance ended on a new timeline, which is what tells a catalogue that a node was promoted without it.
func (h *restoreHooks) Claim(ctx context.Context, group int, server string) error {
	c, err := mapSession(ctx, h.svc)
	if err != nil {
		return err
	}
	var dbs []string
	rows, qerr := c.Query(ctx, `SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate AND datname NOT IN ('postgres', $1) ORDER BY datname`, sysdb.Database)
	if qerr == nil {
		for rows.Next() {
			var d string
			if rows.Scan(&d) == nil {
				dbs = append(dbs, d)
			}
		}
		rows.Close()
	}
	if err := h.claimIn(ctx, c, group, server); err != nil {
		_ = c.Close(context.WithoutCancel(ctx))
		return err
	}
	_ = c.Close(context.WithoutCancel(ctx))
	for _, db := range dbs {
		dc, err := h.svc.ServiceConn(ctx, db)
		if err != nil {
			return fmt.Errorf("connecting to the database %s: %w", db, err)
		}
		info, err := extguard.Verify(ctx, dc, extguard.Shard)
		if err != nil || !info.Present {
			_ = dc.Close(context.WithoutCancel(ctx))
			if err != nil {
				return fmt.Errorf("the extension of the database %s: %w", db, err)
			}
			continue // a database without the extension has no catalogue to follow
		}
		err = h.claimIn(ctx, dc, group, server)
		_ = dc.Close(context.WithoutCancel(ctx))
		if err != nil {
			return fmt.Errorf("the catalogue of the database %s: %w", db, err)
		}
	}
	return nil
}

// claimIn is Claim in the catalogue of one database, on the session c.
func (h *restoreHooks) claimIn(ctx context.Context, c *pgx.Conn, group int, server string) error {
	var node int32
	if err := c.QueryRow(ctx, `SELECT node_id FROM kingres.node WHERE group_id = $1 AND host = $2 ORDER BY (role = 'primary') DESC, node_id LIMIT 1`, group, server).Scan(&node); err != nil {
		return fmt.Errorf("the catalogue has no node of group %d on %s: %w", group, server, err)
	}
	// The restored instance has the extensions as its backup had them, which can be a version behind: promote_node would refuse it.
	var host string
	var port int
	if err := c.QueryRow(ctx, `SELECT host, port FROM kingres.node WHERE node_id = $1`, node).Scan(&host, &port); err != nil {
		return fmt.Errorf("the catalogue has no node %d: %w", node, err)
	}
	if _, to, err := ensureShardCurrentAt(ctx, h.svc, c, c.Config().Database, host, port); err != nil {
		slog.Warn("the extension of the restored instance could not be updated", "database", c.Config().Database, "host", host, "port", port, "error", err)
	} else if to != "" {
		slog.Info("the extension of the restored instance is at the version of the package", "database", c.Config().Database, "host", host, "port", port, "version", to)
	}
	deadline := time.Now().Add(10 * time.Minute)
	for {
		var doc *string
		if err := c.QueryRow(ctx, `SELECT kingres.promote_node($1)::text`, node).Scan(&doc); err != nil {
			return fmt.Errorf("kingres.promote_node(%d): %w", node, err)
		}
		var v struct {
			Status    string            `json:"status"`
			Final     bool              `json:"final"`
			BlockedBy []json.RawMessage `json:"blocked_by"`
		}
		if doc != nil && json.Unmarshal([]byte(*doc), &v) == nil && v.Status == "already" && v.Final && len(v.BlockedBy) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("kingres.promote_node(%d) did not end at \"already\" within ten minutes", node)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// Resolve resolves the prepared transactions and, when the extension has the function, the bucket moves, and runs kingres.check_cluster; what it finds is the report.
func (h *restoreHooks) Resolve(ctx context.Context) (jobs.ResolveReport, error) {
	var rep jobs.ResolveReport
	c, err := mapSession(ctx, h.svc)
	if err != nil {
		return rep, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var before int
	_ = c.QueryRow(ctx, `SELECT count(*) FROM pg_prepared_xacts`).Scan(&before)
	if _, err := c.Exec(ctx, `SELECT kingres.recover_prepared_transactions()`); err != nil {
		return rep, fmt.Errorf("kingres.recover_prepared_transactions: %w", err)
	}
	var left int
	_ = c.QueryRow(ctx, `SELECT count(*) FROM pg_prepared_xacts`).Scan(&left)
	rep.PreparedLeft = left
	if before > left {
		rep.PreparedCommitted = before - left
	}
	var has bool
	_ = c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'kingres' AND p.proname = 'resume_bucket_moves')`).Scan(&has)
	if has {
		if _, err := c.Exec(ctx, `SELECT kingres.resume_bucket_moves()`); err != nil {
			return rep, fmt.Errorf("kingres.resume_bucket_moves: %w", err)
		}
		rep.MovesResolved = 1
	} else {
		rep.Findings = append(rep.Findings, "the bucket moves that were under way were not resumed: this version of the extension has no kingres.resume_bucket_moves()")
	}
	rows, err := c.Query(ctx, `SELECT check_name, coalesce(node_id::text, ''), coalesce(object, ''), coalesce(detail, '') FROM kingres.check_cluster()`)
	if err != nil {
		return rep, fmt.Errorf("kingres.check_cluster: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, node, obj, detail string
		if err := rows.Scan(&kind, &node, &obj, &detail); err != nil {
			return rep, err
		}
		rep.Findings = append(rep.Findings, strings.TrimSpace(fmt.Sprintf("%s: node %s %s %s", kind, node, obj, detail)))
	}
	return rep, rows.Err()
}

// RebuildStandbys makes the standbys of the group again: the old ones follow a timeline that the restore replaced.
func (h *restoreHooks) RebuildStandbys(ctx context.Context, group int) error {
	if h.rebuild == nil {
		return errors.New("this server has no standby service: rebuild the standbys of the group with the standby tools")
	}
	return h.rebuild(ctx, group)
}

// FirstBackup starts the full backup of the group as the last act of the restore (design 13.2 step 16b): until it is complete the group cannot be restored to a point before
// this restore.
func (h *restoreHooks) FirstBackup(ctx context.Context, groups []int, actor string) (int64, error) {
	if h.parts == nil || h.parts.service == nil {
		return 0, errors.New("this server cannot start a backup")
	}
	t, err := h.parts.service.StartRun(ctx, service.RunRequest{Kind: "full", Groups: groups, Trigger: "afterRestore"}, actor)
	if err != nil {
		return 0, err
	}
	return t.ID, nil
}
