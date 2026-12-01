// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// The rows the keeper keeps in the system database (design sections 5 and 12): warm_observed, one row per policy and instance, rewritten when a pass or
// a reading ends and never every tick; warm_instance, the re-warm allowance of the hour; and reads of the tasks and the runs that the tick needs.

// Observed is a row of warm_observed.
type Observed struct {
	PolicyID            int64
	ServerID            string
	InstanceID          int
	Role                string
	State               string
	Reason              string
	Relations           int
	ExpectedBytes       int64
	ExpectedExact       bool
	ResidentBytes       *int64
	ObservedAt          *time.Time
	LastPassAt          *time.Time
	LastPassReason      string
	ConsecutiveFailures int
	NextPassNotBefore   *time.Time
	PlanSignature       string
	Cursor              json.RawMessage
}

// ObsKey names a row.
type ObsKey struct {
	Policy   int64
	Server   string
	Instance int
}

// LoadObserved reads every row of warm_observed.
func (c *Core) LoadObserved(ctx context.Context) (map[ObsKey]Observed, error) {
	out := map[ObsKey]Observed{}
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT policy_id, server_id, instance_id, role, state, coalesce(reason, ''), relations, expected_bytes, expected_exact, resident_bytes,
				observed_at, last_pass_at, coalesce(last_pass_reason, ''), consecutive_failures, next_pass_not_before, coalesce(plan_signature, ''), cursor
			FROM kingres_cp.warm_observed`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o Observed
			if err := rows.Scan(&o.PolicyID, &o.ServerID, &o.InstanceID, &o.Role, &o.State, &o.Reason, &o.Relations, &o.ExpectedBytes, &o.ExpectedExact, &o.ResidentBytes,
				&o.ObservedAt, &o.LastPassAt, &o.LastPassReason, &o.ConsecutiveFailures, &o.NextPassNotBefore, &o.PlanSignature, &o.Cursor); err != nil {
				return err
			}
			out[ObsKey{o.PolicyID, o.ServerID, o.InstanceID}] = o
		}
		return rows.Err()
	})
	return out, err
}

// SaveObserved writes the rows of one pass or reading in one transaction. A row whose policy was deleted meanwhile is skipped (the foreign key
// would refuse it).
func (c *Core) SaveObserved(ctx context.Context, rows []Observed) error {
	if len(rows) == 0 {
		return nil
	}
	return c.Run(ctx, func(tx pgx.Tx) error {
		for _, o := range rows {
			var cur any
			if len(o.Cursor) > 0 {
				cur = []byte(o.Cursor)
			}
			_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.warm_observed (policy_id, server_id, instance_id, role, state, reason, relations, expected_bytes, expected_exact, resident_bytes,
					observed_at, last_pass_at, last_pass_reason, consecutive_failures, next_pass_not_before, plan_signature, cursor)
				SELECT $1, $2, $3, $4, $5, NULLIF($6, ''), $7, $8, $9, $10, $11, $12, NULLIF($13, ''), $14, $15, NULLIF($16, ''), $17::jsonb
				WHERE EXISTS (SELECT 1 FROM kingres_cp.warm_policy WHERE id = $1)
				ON CONFLICT (policy_id, server_id, instance_id) DO UPDATE SET role = EXCLUDED.role, state = EXCLUDED.state, reason = EXCLUDED.reason, relations = EXCLUDED.relations,
					expected_bytes = EXCLUDED.expected_bytes, expected_exact = EXCLUDED.expected_exact, resident_bytes = EXCLUDED.resident_bytes, observed_at = EXCLUDED.observed_at,
					last_pass_at = EXCLUDED.last_pass_at, last_pass_reason = EXCLUDED.last_pass_reason, consecutive_failures = EXCLUDED.consecutive_failures,
					next_pass_not_before = EXCLUDED.next_pass_not_before, plan_signature = EXCLUDED.plan_signature, cursor = EXCLUDED.cursor`,
				o.PolicyID, o.ServerID, o.InstanceID, o.Role, o.State, o.Reason, o.Relations, o.ExpectedBytes, o.ExpectedExact, o.ResidentBytes,
				o.ObservedAt, o.LastPassAt, o.LastPassReason, o.ConsecutiveFailures, o.NextPassNotBefore, o.PlanSignature, cur)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// ForgetObservedInstances deletes the rows of instances that no longer exist (a server that was removed).
func (c *Core) ForgetObservedInstances(ctx context.Context, keep map[Key]bool) error {
	obs, err := c.LoadObserved(ctx)
	if err != nil {
		return err
	}
	gone := map[Key]bool{}
	for k := range obs {
		if !keep[Key{k.Server, k.Instance}] {
			gone[Key{k.Server, k.Instance}] = true
		}
	}
	if len(gone) == 0 {
		return nil
	}
	return c.Run(ctx, func(tx pgx.Tx) error {
		for k := range gone {
			if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.warm_observed WHERE server_id = $1 AND instance_id = $2`, k.ServerID, k.InstanceID); err != nil {
				return err
			}
		}
		return nil
	})
}

// Rewarm is the re-warm allowance of one instance: the bytes the keeper re-read in the hour that began at Hour.
type Rewarm struct {
	Hour  time.Time
	Bytes int64
}

// LoadRewarm reads the allowance rows.
func (c *Core) LoadRewarm(ctx context.Context) (map[Key]Rewarm, error) {
	out := map[Key]Rewarm{}
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT server_id, instance_id, rewarm_hour, rewarm_bytes FROM kingres_cp.warm_instance WHERE rewarm_hour IS NOT NULL`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k Key
			var r Rewarm
			if err := rows.Scan(&k.ServerID, &k.InstanceID, &r.Hour, &r.Bytes); err != nil {
				return err
			}
			out[k] = r
		}
		return rows.Err()
	})
	return out, err
}

// AddRewarm adds bytes to the allowance of the hour that begins at hour; a row of an older hour starts again from zero.
func (c *Core) AddRewarm(ctx context.Context, k Key, hour time.Time, bytes int64) error {
	return c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.warm_instance (server_id, instance_id, rewarm_hour, rewarm_bytes) VALUES ($1, $2, $3, $4)
			ON CONFLICT (server_id, instance_id) DO UPDATE SET
				rewarm_bytes = CASE WHEN kingres_cp.warm_instance.rewarm_hour = EXCLUDED.rewarm_hour THEN kingres_cp.warm_instance.rewarm_bytes + EXCLUDED.rewarm_bytes ELSE EXCLUDED.rewarm_bytes END,
				rewarm_hour = EXCLUDED.rewarm_hour`, k.ServerID, k.InstanceID, hour, bytes)
		return err
	})
}

// EndedTasksSince counts the tasks of the given kinds that ended (done or failed) after since.
func (c *Core) EndedTasksSince(ctx context.Context, kinds []string, since time.Time) (map[string]int, error) {
	out := map[string]int{}
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT kind, count(*) FROM kingres_cp.task WHERE kind = ANY ($1::text[]) AND state IN ('done', 'failed') AND updated_at > $2 GROUP BY kind`, kinds, since)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var n int
			if err := rows.Scan(&k, &n); err != nil {
				return err
			}
			out[k] = n
		}
		return rows.Err()
	})
	return out, err
}

// RunInstances are the instances where a manual run works now (O6): an item that is pending, running or interrupted of a run that is pending or running
// (a run whose pause flag is set does not work). The keeper does not start a pass there, and a pass that runs there ends at its next slice.
func (c *Core) RunInstances(ctx context.Context) (map[Key]bool, error) {
	out := map[Key]bool{}
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT DISTINCT i.server_id, i.instance_id FROM kingres_cp.warm_run_item i JOIN kingres_cp.warm_run r ON r.id = i.run_id
			WHERE r.state IN ('pending', 'running') AND NOT r.paused AND i.state IN ('pending', 'running', 'interrupted')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k Key
			if err := rows.Scan(&k.ServerID, &k.InstanceID); err != nil {
				return err
			}
			out[k] = true
		}
		return rows.Err()
	})
	return out, err
}

// RunWorksOn says whether a run works on the instance (the give-way function of a pass of the keeper reads it before every slice).
func (c *Core) RunWorksOn(ctx context.Context, server string, instance int) (bool, error) {
	var yes bool
	err := c.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.warm_run_item i JOIN kingres_cp.warm_run r ON r.id = i.run_id
			WHERE i.server_id = $1 AND i.instance_id = $2 AND r.state IN ('pending', 'running') AND NOT r.paused AND i.state IN ('pending', 'running', 'interrupted'))`, server, instance).Scan(&yes)
	})
	return yes, err
}
