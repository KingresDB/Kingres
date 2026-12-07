// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
)

// The real Ext: the SQL calls of the seams document, one per method, on a service connection to the node.
//
// Rules that hold for every call (the seams document, section 3):
//   - Before anything in the schema kingres is read or called, the connection is checked with extguard (the sharding extension is there, owned by a superuser,
//     and nothing but extensions is in its schema). An untrusted schema is an error. Then the objects that atomic visibility needs are looked up in the catalogues
//     (capability.go; no version number is compared): a node that lacks one is answered without a call into the schema (Status reports what is missing, every
//     other method fails with a *MissingObjectsError, which is ErrUnsupported).
//   - Every name is schema-qualified and every value is a bind parameter; the session has a fixed search_path (cluster.SafeSession), which is the dialer's duty.
//   - The functions are written by the extension's owner; the service role (and a superuser) may call them, ordinary roles may not.

// Conn is what PGExt needs of a connection; *pgx.Conn is one.
type Conn interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Close(ctx context.Context) error
}

// Dialer opens a service connection to database db of the instance n (the primary or the standby; a write call is made on a primary).
type Dialer interface {
	Dial(ctx context.Context, n Node, db string) (Conn, error)
}

// PGExt is the Ext on PostgreSQL. InstanceDB is the database in which the instance-level calls (the action, the kill switch) are made: one in which the
// extension is installed (default: the system database).
type PGExt struct {
	Dialer     Dialer
	InstanceDB string
	// Guard checks the extension schema on a connection; nil is extguard.Verify. Tests replace it to show that nothing is called when it refuses.
	Guard func(ctx context.Context, c Conn) (extguard.Info, error)
}

// The SQL of the seam. They are the contract with the extension; kingres/docs/design/phase8-av-seams.md lists the same statements.
const (
	sqlStatus = `SELECT version, mode, scope, recording, kill, window_action, dtx_window_ms, av_slop_ms, dtx_member_retention_ms, settings_hash,
	group_ready, ready_age_ms, group_note, cluster_ready, expected_hash, catalog_version,
	young, clock_anomaly, last_overrun_age_ms, oldest_prepared_age_ms, member_rows, decided_pending_age_ms, incident_rows
	FROM kingres.av_node_status()`
	sqlMetrics    = `SELECT name, labels, value FROM kingres.av_metrics()`
	sqlPrepared   = `SELECT gid, age_ms FROM kingres.av_prepared($1::bigint)`
	sqlSetMode    = `SELECT kingres.av_set_mode($1::text, $2::text)`
	sqlSetAction  = `SELECT kingres.av_set_window_action($1::text)`
	sqlSetKill    = `SELECT kingres.av_set_kill($1::boolean)`
	sqlSetReady   = `SELECT kingres.av_set_ready($1::boolean, $2::text)`
	sqlPushString = `SELECT kingres.av_push_cluster($1::boolean, $2::text, $3::bigint, $4::text)`
)

func (p *PGExt) instanceDB() string {
	if p.InstanceDB == "" {
		return "kingres_system"
	}
	return p.InstanceDB
}

// open dials, checks the extension schema and the capability of the node, and returns the connection with the installed version (for display only) and the
// objects the node lacks. A node that lacks any gives a *MissingObjectsError when require is true; when it is false the list is returned and the caller makes no
// call into the schema.
func (p *PGExt) open(ctx context.Context, n Node, db string, require bool) (Conn, string, []string, error) {
	c, err := p.Dialer.Dial(ctx, n, db)
	if err != nil {
		return nil, "", nil, err
	}
	guard := p.Guard
	if guard == nil {
		guard = func(ctx context.Context, c Conn) (extguard.Info, error) {
			return extguard.Verify(ctx, c, extguard.Shard)
		}
	}
	info, err := guard(ctx, c)
	if err != nil {
		_ = c.Close(context.WithoutCancel(ctx))
		return nil, "", nil, err
	}
	ver := ""
	var missing []string
	if info.Present {
		ver = info.Version
		if missing, err = capability(ctx, c); err != nil {
			_ = c.Close(context.WithoutCancel(ctx))
			return nil, "", nil, err
		}
	} else {
		missing = []string{extensionAbsent}
	}
	if require && len(missing) > 0 {
		_ = c.Close(context.WithoutCancel(ctx))
		return nil, ver, nil, &MissingObjectsError{Node: n, Missing: missing}
	}
	return c, ver, missing, nil
}

func msDur(v *int64) *time.Duration {
	if v == nil {
		return nil
	}
	d := time.Duration(*v) * time.Millisecond
	return &d
}

// Status implements Ext.
func (p *PGExt) Status(ctx context.Context, n Node, db string) (NodeStatus, error) {
	c, ver, missing, err := p.open(ctx, n, db, false)
	if err != nil {
		return NodeStatus{}, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if len(missing) > 0 {
		// No call into the schema: an absent or incomplete extension is a fact the caller turns into a refusal.
		return NodeStatus{Version: ver, Missing: missing}, nil
	}
	var s NodeStatus
	var mode, scope, action string
	var window, slopMs, retMs, readyAge int64
	var overrun, oldest, pending *int64
	err = c.QueryRow(ctx, sqlStatus).Scan(&s.Version, &mode, &scope, &s.Recording, &s.Kill, &action, &window, &slopMs, &retMs, &s.SettingsHash,
		&s.GroupReady, &readyAge, &s.GroupNote, &s.ClusterReady, &s.ExpectedHash, &s.CatalogVersion,
		&s.Young, &s.ClockAnomaly, &overrun, &oldest, &s.MemberRows, &pending, &s.IncidentRows)
	if err != nil {
		return NodeStatus{}, fmt.Errorf("kingres.av_node_status on %s: %w", n, err)
	}
	s.Mode, s.Scope, s.Action = Mode(mode), Scope(scope), Action(action)
	s.DtxWindow = time.Duration(window) * time.Millisecond
	s.Slop, s.Retention = time.Duration(slopMs)*time.Millisecond, time.Duration(retMs)*time.Millisecond
	s.ReadyAge = time.Duration(readyAge) * time.Millisecond
	s.LastOverrunAge, s.OldestPreparedAge, s.DecidedPendingAge = msDur(overrun), msDur(oldest), msDur(pending)
	return s, nil
}

// Metrics implements Ext.
func (p *PGExt) Metrics(ctx context.Context, n Node, db string) ([]MetricRow, error) {
	c, _, _, err := p.open(ctx, n, db, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	rows, err := c.Query(ctx, sqlMetrics)
	if err != nil {
		return nil, fmt.Errorf("kingres.av_metrics on %s: %w", n, err)
	}
	defer rows.Close()
	var out []MetricRow
	for rows.Next() {
		var r MetricRow
		if err := rows.Scan(&r.Name, &r.Labels, &r.Value); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Prepared implements Ext.
func (p *PGExt) Prepared(ctx context.Context, n Node, db string, minAge time.Duration) ([]PreparedTx, error) {
	c, _, _, err := p.open(ctx, n, db, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	rows, err := c.Query(ctx, sqlPrepared, minAge.Milliseconds())
	if err != nil {
		return nil, fmt.Errorf("kingres.av_prepared on %s: %w", n, err)
	}
	defer rows.Close()
	var out []PreparedTx
	for rows.Next() {
		var t PreparedTx
		var age int64
		if err := rows.Scan(&t.GID, &age); err != nil {
			return nil, err
		}
		t.Age = time.Duration(age) * time.Millisecond
		out = append(out, t)
	}
	return out, rows.Err()
}

func (p *PGExt) call(ctx context.Context, n Node, db, what, sql string, args ...any) error {
	c, _, _, err := p.open(ctx, n, db, true)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if _, err := c.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("%s on %s: %w", what, n, err)
	}
	return nil
}

// SetMode implements Ext.
func (p *PGExt) SetMode(ctx context.Context, n Node, db string, mode Mode, scope Scope) error {
	return p.call(ctx, n, db, "kingres.av_set_mode", sqlSetMode, string(mode), string(scope))
}

// SetWindowAction implements Ext.
func (p *PGExt) SetWindowAction(ctx context.Context, n Node, action Action) error {
	return p.call(ctx, n, p.instanceDB(), "kingres.av_set_window_action", sqlSetAction, string(action))
}

// SetKill implements Ext.
func (p *PGExt) SetKill(ctx context.Context, n Node, on bool) error {
	return p.call(ctx, n, p.instanceDB(), "kingres.av_set_kill", sqlSetKill, on)
}

// SetGroupReady implements Ext.
func (p *PGExt) SetGroupReady(ctx context.Context, n Node, db string, ready bool, note string) error {
	return p.call(ctx, n, db, "kingres.av_set_ready", sqlSetReady, ready, note)
}

// PushCluster implements Ext.
func (p *PGExt) PushCluster(ctx context.Context, n Node, db string, c ClusterState) error {
	return p.call(ctx, n, db, "kingres.av_push_cluster", sqlPushString, c.Ready, c.SettingsHash, c.CatalogVersion, c.Note)
}

var _ Ext = (*PGExt)(nil)

// Statements lists the SQL of the seam by method name, for the check that the seams document states the same statements.
func Statements() map[string]string {
	return map[string]string{
		"Status": sqlStatus, "Metrics": sqlMetrics, "Prepared": sqlPrepared, "SetMode": sqlSetMode, "SetWindowAction": sqlSetAction,
		"SetKill": sqlSetKill, "SetGroupReady": sqlSetReady, "PushCluster": sqlPushString,
	}
}
