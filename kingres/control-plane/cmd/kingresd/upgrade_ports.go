// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconfig"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradebackend"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The ports of the upgrade over what kingresd already has. The reads of the leader's own records are upgradebackend.SysCatalog (tested against the tables); what is here talks to
// the databases of the cluster, the other servers, the configuration push and the failover service.

// ---- the databases

type upgradeDatabases struct {
	svc *cluster.Service
	o   *ops.Ops
}

func (u upgradeDatabases) Databases(ctx context.Context) ([]string, error) {
	return u.o.UpgradeDatabases(ctx)
}

// boundFinding is the finding of kingres.check_cluster() (from kingres_shard 0.16) that names a partition whose bound in the catalog is not the one of its leaves.
const boundFinding = "dist_partition_bound"

// CheckCluster runs kingres.check_cluster() where the shard extension is installed (a database without it has nothing to check); every row it returns is a problem
// for an upgrade. A row boundFinding is not: the partition was made so by an older release, no upgrade changes it or is harmed by it, only the administrator can
// correct it, and until then no policy retires it. It is logged and does not stop a run that has updated the servers already.
func (u upgradeDatabases) CheckCluster(ctx context.Context, db string) ([]string, error) {
	c, err := u.svc.ServiceConn(ctx, db)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return checkClusterLines(ctx, c, db, u.o.Log)
}

func checkClusterLines(ctx context.Context, c *pgx.Conn, db string, log *slog.Logger) ([]string, error) {
	var has bool
	if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'kingres_shard')`).Scan(&has); err != nil || !has {
		return nil, err
	}
	rows, err := c.Query(ctx, `SELECT check_name, coalesce(node_id::text, ''), coalesce(object, ''), coalesce(detail, '') FROM kingres.check_cluster()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name, node, object, detail string
		if err := rows.Scan(&name, &node, &object, &detail); err != nil {
			return nil, err
		}
		if name == boundFinding {
			log.Warn("a partition of a distributed table has other bounds on some servers or in the catalog; it does not stop the upgrade, and no time partition policy retires it until it is corrected",
				"database", db, "node", node, "partition", object, "detail", detail)
			continue
		}
		line := name
		if node != "" {
			line += " (node " + node + ")"
		}
		if object != "" {
			line += " " + object
		}
		if detail != "" {
			line += ": " + detail
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	locks, err := ownerRepairLocks(ctx, c)
	return append(out, locks...), err
}

// ownerRepairLocksSQL is asked of each primary before anything is replaced: the update of kingres_shard to 0.15 changes the owner of the bucket partitions in one transaction,
// which keeps a lock on each relation it changes. The answer is empty, or the value that max_locks_per_transaction must have at least. The count is the one of the update script
// (contrib/kingres_shard, kingres_shard--0.14--0.15.sql).
const ownerRepairLocksSQL = `WITH RECURSIVE t(oid, owner) AS (
    (SELECT i.inhrelid, p.relowner
       FROM kingres.dist_table d
       JOIN pg_catalog.pg_class p ON p.oid = d.relid::pg_catalog.oid
       JOIN pg_catalog.pg_inherits i ON i.inhparent = p.oid
      WHERE d.method = 'hash'
     UNION
     SELECT i.inhrelid, p.relowner
       FROM pg_catalog.pg_class p
       JOIN pg_catalog.pg_inherits i ON i.inhparent = p.oid
       JOIN pg_catalog.pg_class c ON c.oid = i.inhrelid
       JOIN pg_catalog.pg_roles o ON o.oid = c.relowner
      WHERE p.relkind = 'p' AND p.relname ~ '^kingres_shadow_[0-9]+$' AND c.relname ~ '_b[0-9]{4}$' AND o.rolsuper)
    UNION ALL
    SELECT i.inhrelid, t.owner FROM t JOIN pg_catalog.pg_inherits i ON i.inhparent = t.oid),
w AS (
    SELECT COALESCE(pg_catalog.sum(1 + (SELECT pg_catalog.count(*) FROM pg_catalog.pg_index x WHERE x.indrelid = c.oid)
                                   + CASE WHEN c.reltoastrelid <> 0 THEN 2 ELSE 0 END), 0)::pg_catalog.int8 AS need
      FROM t JOIN pg_catalog.pg_class c ON c.oid = t.oid
     WHERE c.relowner <> t.owner
       AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_extension e WHERE e.extname = 'kingres_shard' AND e.extversion IN ('0.15', '0.16'))),
s AS (
    SELECT pg_catalog.current_setting('max_connections')::pg_catalog.int8 + pg_catalog.current_setting('max_prepared_transactions')::pg_catalog.int8 AS sessions,
           pg_catalog.current_setting('max_locks_per_transaction')::pg_catalog.int8 AS per)
SELECT CASE WHEN w.need * 2 > s.per * s.sessions THEN ((w.need * 2 + s.sessions - 1) / s.sessions)::pg_catalog.text ELSE '' END FROM w, s`

// ownerRepairLocks names the primaries on which the update of kingres_shard in the database of c would run out of locks.
func ownerRepairLocks(ctx context.Context, c *pgx.Conn) ([]string, error) {
	rows, err := c.Query(ctx, `SELECT n.node_id::text, coalesce(kingres.internal_exec_scalar(n.node_id, $1, 20000), '')
	                             FROM kingres.node n
	                            WHERE n.is_active AND n.role = 'primary'
	                              AND EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'kingres_shard' AND extversion NOT IN ('0.15', '0.16'))
	                            ORDER BY n.node_id`, ownerRepairLocksSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var node, need string
		if err := rows.Scan(&node, &need); err != nil {
			return nil, err
		}
		if need != "" {
			out = append(out, "the update of kingres_shard needs more locks on node "+node+": set max_locks_per_transaction to at least "+need+", on its standbys first and then on the server itself, and restart them before the upgrade")
		}
	}
	return out, rows.Err()
}

func (u upgradeDatabases) Extensions(ctx context.Context, db string) ([]upgradesvc.ExtensionFacts, error) {
	c, err := u.svc.ServiceConn(ctx, db)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	rows, err := c.Query(ctx, `SELECT extname::text, extversion::text FROM pg_extension WHERE extname LIKE 'kingres\_%' ORDER BY extname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []upgradesvc.ExtensionFacts
	for rows.Next() {
		var e upgradesvc.ExtensionFacts
		e.Database = db
		if err := rows.Scan(&e.Name, &e.Version); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- the servers

// upgradeServers reads the instance state of a server: this server's from the service, another's over the internal API (GET /instance/status, which the leader may call), and the
// replication and the leases from the records of the leader.
type upgradeServers struct {
	svc     *cluster.Service
	members *membership.Manager
	self    string
	cat     upgradebackend.SysCatalog
}

func (u upgradeServers) status(ctx context.Context, server string) (wire.InstanceStatus, error) {
	if server == u.self {
		return u.svc.InstanceStatus(ctx), nil
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var st wire.InstanceStatus
	err := u.members.Client.Do(cctx, server, http.MethodGet, "/instance/status", nil, &st)
	return st, err
}

// Flags: the service answers (the call reached it); an instance that exists and does not run was stopped by an operator, since nothing else leaves a server in that state while its
// kingresd runs, and an upgrade never starts it.
func (u upgradeServers) Flags(ctx context.Context, server string) (upgradebackend.ServerFlags, error) {
	st, err := u.status(ctx, server)
	if err != nil {
		return upgradebackend.ServerFlags{}, err
	}
	return upgradebackend.ServerFlags{ServiceRunning: true, InstancesRunning: st.Running, StoppedOnPurpose: st.Exists && !st.Running}, nil
}

func (u upgradeServers) Instances(ctx context.Context, server string) (upgradebackend.InstanceHealth, error) {
	st, err := u.status(ctx, server)
	if err != nil {
		return upgradebackend.InstanceHealth{}, err
	}
	ok, held, detail, err := u.cat.ServerReplication(ctx, server)
	if err != nil {
		return upgradebackend.InstanceHealth{}, err
	}
	h := upgradebackend.InstanceHealth{InstancesRunning: st.Running, StandbysInSync: ok, LeasesHeld: held, Detail: detail}
	if !st.Running {
		h.Detail = "the instances of the server do not run"
	}
	return h, nil
}

// ---- the settings

// upgradeSettings sets the cluster-level values through the configuration push (config.apply, actor "upgrade") and waits for the task to end, which it does when every server holds
// the values.
type upgradeSettings struct {
	l     *pgconfig.Leader
	tasks upgradeTasks
}

const upgradeSettingsWait = 10 * time.Minute

// ClusterValues reads the override at the cluster level of each setting, "" when there is none. A name that the cluster does not know is an error.
func (s upgradeSettings) ClusterValues(ctx context.Context, names []string) (map[string]string, error) {
	out := map[string]string{}
	for _, n := range names {
		p, err := s.l.GetParameter(ctx, n)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		out[n] = ""
		for _, ov := range p.Overrides {
			if ov.Level == pgconfig.LevelCluster {
				out[n] = ov.Value
			}
		}
	}
	return out, nil
}

// Apply sets the values; a setting that holds the wanted value already is left out (the push refuses a change that changes nothing), and "" removes the override.
func (s upgradeSettings) Apply(ctx context.Context, values map[string]string) error {
	names := make([]string, 0, len(values))
	for n := range values {
		names = append(names, n)
	}
	sort.Strings(names)
	have, err := s.ClusterValues(ctx, names)
	if err != nil {
		return err
	}
	var req api.ConfigChangeRequest
	for _, n := range names {
		if have[n] == values[n] {
			continue
		}
		item := api.ConfigChangeItem{Name: n, Level: pgconfig.LevelCluster}
		if v := values[n]; v != "" {
			item.Value = &v
		}
		req.Changes = append(req.Changes, item)
	}
	if len(req.Changes) == 0 {
		return nil
	}
	t, _, err := s.l.StartApply(ctx, "upgrade", req, 0)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(upgradeSettingsWait)
	for {
		got, err := s.tasks.Get(ctx, t.ID)
		if err != nil {
			return err
		}
		switch got.State {
		case task.Done:
			return nil
		case task.Failed:
			return fmt.Errorf("the configuration push (task %d) ended %s", t.ID, got.State)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the configuration push (task %d) did not end within %s", t.ID, upgradeSettingsWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// ---- the primaries

// upgradePrimaries is the restore of the preferred primaries of the failover service.
type upgradePrimaries struct {
	fo    *failover.Service
	tasks upgradeTasks
}

func (p upgradePrimaries) Displaced(ctx context.Context) (bool, error) {
	in, err := p.fo.ResolveRestore(ctx, "upgrade", failover.RestoreRequest{})
	if err != nil {
		return false, err
	}
	return len(in.Groups) > 0, nil
}

func (p upgradePrimaries) Restore(ctx context.Context) error {
	t, _, err := p.fo.StartRestore(ctx, "upgrade", failover.RestoreRequest{})
	if err != nil {
		return err
	}
	if t == nil {
		return nil
	}
	for deadline := time.Now().Add(upgradeSettingsWait); ; {
		got, err := p.tasks.Get(ctx, t.ID)
		if err != nil {
			return err
		}
		switch got.State {
		case task.Done:
			return nil
		case task.Failed, task.Paused:
			return fmt.Errorf("the restore of the preferred primaries (task %d) is %s: see the Replication page", t.ID, got.State)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the restore of the preferred primaries (task %d) did not end within %s", t.ID, upgradeSettingsWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// restoreOf is Service.Restore: the restore from the Upgrade page, in the stop state.
func restoreOf(fo *failover.Service) func(ctx context.Context, actor string) (task.Task, error) {
	if fo == nil {
		return nil
	}
	return func(ctx context.Context, actor string) (task.Task, error) {
		t, _, err := fo.StartRestore(ctx, actor, failover.RestoreRequest{})
		if err != nil {
			return task.Task{}, err
		}
		if t == nil {
			return task.Task{}, errors.New("no restore was started")
		}
		return *t, nil
	}
}

// ---- the atomic visibility modes

// noVisibility is the port of a tree without phase 8: no database has a mode above off, so there is nothing to record, lower or restore, and the preflight says so by listing
// none. When phase 8 lands its own operation replaces this.
type noVisibility struct{}

func (noVisibility) Modes(context.Context) ([]upgradesvc.VisibilityDB, error) { return nil, nil }
func (noVisibility) SetOff(context.Context) error                             { return nil }
func (noVisibility) Restore(context.Context) ([]string, error)                { return nil, nil }

// ---- the keys of the configuration file

// configKeysOf reads the top-level keys of the JSON configuration file of this server (none when there is no file or it is not a JSON object).
func configKeysOf(path string) func() []string {
	return func() []string {
		if path == "" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(b, &m) != nil {
			return nil
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, strings.TrimSpace(k))
		}
		sort.Strings(keys)
		return keys
	}
}
