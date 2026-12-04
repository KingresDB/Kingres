// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The hooks of Warm-up at the end of the operations of the console that change the oid of a table on purpose (design section 5, ADR 0048): the policy of
// the table follows it in the same operation, or is removed with the database. Every hook is best effort: its error is logged and never fails the task it
// is in (an ALTER that succeeded is not reported failed because of the feature, rule 8), and with the feature off it reads the setting and returns.

// withRebind wraps the last step of a table task so that, when it has ended well, the policy of the table is bound to the table now at its name.
func (o *Ops) withRebind(steps []task.Step, db, schema, table string) []task.Step {
	if len(steps) == 0 || db == "" || table == "" {
		return steps
	}
	out := append([]task.Step(nil), steps...)
	last := out[len(out)-1]
	run := last.Run
	last.Run = func(ctx context.Context, env *task.Env) error {
		err := run(ctx, env)
		if err == nil {
			o.warmupRebind(ctx, db, schema, table)
		}
		return err
	}
	out[len(out)-1] = last
	return out
}

func (o *Ops) warmupRebind(ctx context.Context, db, schema, table string) {
	if o.rebindOverride != nil {
		o.rebindOverride(ctx, db, schema, table)
		return
	}
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if err := o.Warmup().Rebind(c, o.WarmupInspector(), db, schema, table); err != nil && o.Log != nil {
		o.Log.Warn("warm-up: the policy of a table could not follow it", "database", db, "table", schema+"."+table, "error", err)
	}
}

// withDropDatabase wraps the last step of database.drop: the policies of the database and its switch go with it.
func (o *Ops) withDropDatabase(steps []task.Step, db string) []task.Step {
	if len(steps) == 0 || db == "" {
		return steps
	}
	out := append([]task.Step(nil), steps...)
	last := out[len(out)-1]
	run := last.Run
	last.Run = func(ctx context.Context, env *task.Env) error {
		err := run(ctx, env)
		if err == nil {
			if o.dropDBOverride != nil {
				o.dropDBOverride(ctx, db)
			} else if derr := o.Warmup().DropDatabase(context.WithoutCancel(ctx), db); derr != nil && o.Log != nil {
				o.Log.Warn("warm-up: the policies of a dropped database could not be removed", "database", db, "error", derr)
			}
		}
		return err
	}
	out[len(out)-1] = last
	return out
}
