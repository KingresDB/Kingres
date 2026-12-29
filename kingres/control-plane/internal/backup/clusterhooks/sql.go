// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterhooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Dial opens a session of the service role on one database of the primary that the call is about.
type Dial func(ctx context.Context, database string) (*pgx.Conn, error)

// userDatabases are the databases whose sequences a restore reads and raises: every database that takes connections and is not a template and not the system database (its
// sequences are restored with it and never handed out to anyone else). The maintenance database postgres is one of them: a client may keep tables, and so sequences, there.
const userDatabases = `SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate AND datname <> 'kingres_system' ORDER BY datname`

// ReadSequences reads the last_value of every sequence, used or not (a sequence that was not used at the restore point may be used since, and then the restored one must be raised
// over what it handed out: the reading of an unused one is marked NeverCalled and has the value before its first) in every user database of
// the instance that dial reaches.
func ReadSequences(ctx context.Context, dial Dial) ([]Sequence, error) {
	maint, err := dial(ctx, "postgres")
	if err != nil {
		return nil, fmt.Errorf("connecting to the maintenance database: %w", err)
	}
	var dbs []string
	rows, err := maint.Query(ctx, userDatabases)
	if err != nil {
		_ = maint.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			_ = maint.Close(context.WithoutCancel(ctx))
			return nil, err
		}
		dbs = append(dbs, d)
	}
	rows.Close()
	_ = maint.Close(context.WithoutCancel(ctx))
	var out []Sequence
	for _, d := range dbs {
		c, err := dial(ctx, d)
		if err != nil {
			return nil, fmt.Errorf("connecting to database %s: %w", d, err)
		}
		rs, err := c.Query(ctx, `SELECT schemaname, sequencename, last_value, start_value, increment_by, min_value, max_value, cycle FROM pg_sequences ORDER BY schemaname, sequencename`)
		if err != nil {
			_ = c.Close(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("reading the sequences of database %s: %w", d, err)
		}
		for rs.Next() {
			s := Sequence{Database: d}
			var last *int64
			var start int64
			if err := rs.Scan(&s.Schema, &s.Name, &last, &start, &s.Increment, &s.Min, &s.Max, &s.Cycle); err != nil {
				rs.Close()
				_ = c.Close(context.WithoutCancel(ctx))
				return nil, err
			}
			if last != nil {
				s.Value = *last
			} else {
				s.NeverCalled, s.Value = true, start-s.Increment
			}
			out = append(out, s)
		}
		rs.Close()
		_ = c.Close(context.WithoutCancel(ctx))
	}
	return out, nil
}

// RaiseSequences sets each sequence to its value with setval (the next value handed out is the one after it, in the direction of the sequence). A sequence that is not there (it
// was made after the restore point and the restored database does not have it) is skipped, and one whose value is already beyond the one asked for is left alone: setval never
// goes backwards here. A value that the sequence cannot take (outside its limits, SQLSTATE class 22) is skipped too, and is not an error: the plan clamps and reports it, and this
// runs after the point of no return, where one sequence must not stop the rest.
func RaiseSequences(ctx context.Context, dial Dial, to []Sequence) error {
	byDB := map[string][]Sequence{}
	var order []string
	for _, s := range to {
		if _, ok := byDB[s.Database]; !ok {
			order = append(order, s.Database)
		}
		byDB[s.Database] = append(byDB[s.Database], s)
	}
	for _, d := range order {
		c, err := dial(ctx, d)
		if err != nil {
			return fmt.Errorf("connecting to database %s: %w", d, err)
		}
		for _, s := range byDB[d] {
			var cur *int64
			var inc int64
			qn := pgx.Identifier{s.Schema, s.Name}.Sanitize()
			if err := c.QueryRow(ctx, `SELECT last_value, increment_by FROM pg_sequences WHERE schemaname = $1 AND sequencename = $2`, s.Schema, s.Name).Scan(&cur, &inc); err != nil {
				if err == pgx.ErrNoRows {
					continue // the sequence is not in the restored database
				}
				_ = c.Close(context.WithoutCancel(ctx))
				return fmt.Errorf("reading %s.%s: %w", d, qn, err)
			}
			if cur != nil && ((inc >= 0 && *cur >= s.Value) || (inc < 0 && *cur <= s.Value)) {
				continue
			}
			if _, err := c.Exec(ctx, `SELECT setval($1::regclass, $2, true)`, qn, s.Value); err != nil {
				var pe *pgconn.PgError
				if errors.As(err, &pe) && strings.HasPrefix(pe.Code, "22") {
					continue
				}
				_ = c.Close(context.WithoutCancel(ctx))
				return fmt.Errorf("setting %s.%s: %w", d, qn, err)
			}
		}
		_ = c.Close(context.WithoutCancel(ctx))
	}
	return nil
}

// Superseded is the code of a task of the restored system database that the restore ended.
const Superseded = "superseded_by_restore"

// ReconcileInput says what the restored system database is told about the restore that restored it.
type ReconcileInput struct {
	// RestoreID is the id that was announced at the start of the restore.
	RestoreID int64
	// Kind, Target, Plan, Digest and Actor are what the row of the restore holds.
	Kind   string
	Target json.RawMessage
	Plan   json.RawMessage
	Digest string
	Actor  string
	// ScheduleGrace is how far in the future the next time of every schedule is put (default 15 minutes): a schedule whose time passed while the cluster was gone must not
	// start every missed run at once.
	ScheduleGrace time.Duration
	Now           time.Time
	// Own is the task that runs the restore. It is not ended with the others, and its row is written into the restored system database (which was made before the task
	// existed) with the lease the run holds, so that the run and the leader that comes after the managers were restarted go on with it; nil writes none.
	Own *OwnTask
	// Network is the network access rules that were in force before the restore; they are stored in place of those of the restore point, so that nothing that writes
	// the stored rules to a server brings the old ones back (nil: left as they are).
	Network *restorestate.NetworkSnapshot
}

// OwnTask is the restore's own task as the run holds it.
type OwnTask struct {
	Task task.Task
	// Lease is the holder and the epoch of the lease of the run, and LeaseFor how long a renewal makes it last.
	Lease    task.Lease
	LeaseFor time.Duration
}

// ReconcileResult is what Reconcile changed.
type ReconcileResult struct {
	TasksEnded, SchedulesMoved int64
	// UpgradeCleared is true when the state of an upgrade of the cluster (phase 19) was mixed and is none now (design 24): the restored database is from before the upgrade, and
	// whatever the unfinished run left is over.
	UpgradeCleared bool
	// OwnRecorded is true when the row of the restore's own task was written by this call.
	OwnRecorded bool
}

// Reconcile makes the restored system database fit the new reality (design 13.2 step 11): every task that was pending, running or paused when the point was taken is ended as
// failed with the code superseded_by_restore (a failover or a rebalance of the past must not resume over what is now), the next time of every enabled schedule is put in the
// future, and the restore is recorded under the id that was announced at the start (a row that is there already is left as it is: the step is repeatable).
func Reconcile(ctx context.Context, db catalog.DB, in ReconcileInput) (ReconcileResult, error) {
	var res ReconcileResult
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	grace := in.ScheduleGrace
	if grace <= 0 {
		grace = 15 * time.Minute
	}
	errDoc, _ := json.Marshal(map[string]any{"code": Superseded, "message": "the cluster was restored to an earlier point while this task was unfinished; it was ended and must be started again if it is still wanted", "retryable": false})
	var own int64
	if in.Own != nil {
		own = in.Own.Task.ID
	}
	tag, err := db.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed', error = $1::jsonb, cancel_requested = false, lease_holder = NULL, lease_expires_at = NULL, updated_at = now()
		WHERE state IN ('pending', 'running', 'paused') AND id <> $2`, string(errDoc), own)
	if err != nil {
		return res, fmt.Errorf("ending the tasks of the restored system database: %w", err)
	}
	res.TasksEnded = tag.RowsAffected()
	// the upgrade that the restore ends: the state of the cluster is none in the restored system database (it repeats: nothing changes when it is none already)
	tag, err = db.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'none', target = NULL, started_at = NULL, pause_requested = false, start_audited_task = NULL, updated_at = now() WHERE state <> 'none'`)
	if err != nil {
		return res, fmt.Errorf("clearing the state of the upgrade: %w", err)
	}
	res.UpgradeCleared = tag.RowsAffected() > 0
	if in.Own != nil {
		// after the tasks of the past are ended, so that the exclusions of the system database do not refuse the row
		if res.OwnRecorded, err = task.RecordRunning(ctx, db, in.Own.Task, in.Own.Lease, in.Own.LeaseFor); err != nil {
			return res, fmt.Errorf("recording the task of the restore: %w", err)
		}
	}
	if err := StoreNetwork(ctx, db, in.Network); err != nil {
		return res, fmt.Errorf("storing the network access rules: %w", err)
	}
	tag, err = db.Exec(ctx, `UPDATE kingres_cp.backup_schedule SET next_run_at = $1, updated_at = now() WHERE enabled`, now.Add(grace))
	if err != nil {
		return res, fmt.Errorf("moving the schedules: %w", err)
	}
	res.SchedulesMoved = tag.RowsAffected()
	if in.RestoreID > 0 {
		target, plan := nonNull(in.Target), nonNull(in.Plan)
		actor := in.Actor
		if actor == "" {
			actor = "restore"
		}
		kind := in.Kind
		if kind == "" {
			kind = "cluster"
		}
		if _, err := db.Exec(ctx, `INSERT INTO kingres_cp.backup_restore (id, task_id, kind, target, plan, confirm_digest, state, started_at, actor)
			OVERRIDING SYSTEM VALUE VALUES ($1, NULLIF($8::bigint, 0), $2, $3::jsonb, $4::jsonb, $5, 'running', $6, $7) ON CONFLICT (id) DO UPDATE SET task_id = COALESCE(kingres_cp.backup_restore.task_id, EXCLUDED.task_id)`,
			in.RestoreID, kind, string(target), string(plan), in.Digest, now, actor, own); err != nil {
			return res, fmt.Errorf("recording the restore: %w", err)
		}
		// the identity column goes on from what it was at the point: a row made later must not take the id of this one
		if _, err := db.Exec(ctx, `SELECT setval(pg_get_serial_sequence('kingres_cp.backup_restore', 'id'), GREATEST($1::bigint, (SELECT last_value FROM pg_sequences WHERE schemaname = 'kingres_cp' AND sequencename = 'backup_restore_id_seq')), true)`, in.RestoreID); err != nil {
			return res, fmt.Errorf("moving the numbers of the restores: %w", err)
		}
	}
	return res, nil
}

// StoreNetwork is storeNetwork in one transaction (when db can begin one).
func StoreNetwork(ctx context.Context, db catalog.DB, n *restorestate.NetworkSnapshot) error {
	b, ok := db.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		return storeNetwork(ctx, db, n)
	}
	tx, err := b.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := storeNetwork(ctx, tx, n); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// storeNetwork puts the rules of n, those in force before the restore, in the place of the ones of the restored system database. The same rules and TLS
// requirement change nothing, so a second call changes nothing. Other rules are stored under a revision that only goes up: that of n when it is above the restored
// one, else the restored one plus 1 (revisions are not unique over restores, so an equal or higher number says nothing about the rules).
func storeNetwork(ctx context.Context, db catalog.DB, n *restorestate.NetworkSnapshot) error {
	if n == nil {
		return nil
	}
	cur, err := catalog.NetworkInForce(ctx, db)
	if err != nil {
		return err
	}
	if cur == nil {
		return errors.New("the restored system database has no network rules to replace")
	}
	if cur.TLSRequired == n.TLSRequired && sameRules(cur.Rules, n.Rules) {
		return nil
	}
	rev := n.Revision
	if cur.Revision >= rev {
		rev = cur.Revision + 1
	}
	if _, err := db.Exec(ctx, `DELETE FROM kingres_cp.network_rule WHERE revision = $1`, rev); err != nil {
		return err
	}
	for i, r := range n.Rules {
		if _, err := db.Exec(ctx, `INSERT INTO kingres_cp.network_rule (revision, position, rule) VALUES ($1, $2, $3)`, rev, i, string(r)); err != nil {
			return err
		}
	}
	// the revisions that the leader recorded as applied on the servers are those of the restore point: without them a server counts as holding the stored revision,
	// which it does (its restored instances got these rules, and every kingresd writes the stored ones at its start)
	if _, err := db.Exec(ctx, `DELETE FROM kingres_cp.cluster_setting WHERE key = 'network.applied'`); err != nil {
		return err
	}
	_, err = db.Exec(ctx, `UPDATE kingres_cp.network_revision SET revision = $1, tls_required = $2, updated_at = now(), updated_by = $3`, rev, n.TLSRequired, n.UpdatedBy)
	return err
}

// sameRules compares two lists of rules by their content, not by their spelling.
func sameRules(a, b []json.RawMessage) bool {
	return slices.EqualFunc(a, b, func(x, y json.RawMessage) bool {
		var v, w any
		return json.Unmarshal(x, &v) == nil && json.Unmarshal(y, &w) == nil && reflect.DeepEqual(v, w)
	})
}

func nonNull(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage(`{}`)
	}
	return b
}
