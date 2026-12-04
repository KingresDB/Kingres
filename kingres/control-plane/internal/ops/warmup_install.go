// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The task warmup.install (phase 20, design section 14, "Switching Warm-up on for a database", M12): the switch of a database installs pg_prewarm in the
// schema kingres_warmup of the database on the primary of every group that holds it, and pg_buffercache in the reading database (postgres) of each
// instance. The database is switched on only when every server succeeded ("never half on"); a failure undoes what this task created in the user
// database, by its mark, and leaves the database off. pg_buffercache of the reading database is never undone.

// KindWarmupInstall is the task kind; its subject is warmup/database:<name>.
const KindWarmupInstall = "warmup.install"

// ReadingDatabase is the maintenance database of an instance where pg_buffercache is installed for the phase.
const ReadingDatabase = "postgres"

// WarmupInstaller reaches the server side of the install on a server (the local one directly, another one over the internal API).
type WarmupInstaller interface {
	Install(ctx context.Context, server string, req wire.WarmInstallRequest) (wire.WarmInstallResponse, error)
}

type warmupInstallInput struct {
	Database string   `json:"database"`
	Servers  []string `json:"servers"`
	Actor    string   `json:"actor"`
	// RevokePublic takes EXECUTE from PUBLIC on an existing trusted installation of pg_prewarm (the action of the page, audited with the switch).
	RevokePublic bool `json:"revokePublic,omitempty"`
}

const (
	stepWarmCheck  = "Check the installation on server %s"
	stepWarmCreate = "Install on server %s"
	stepWarmRecord = "Switch the database on"
)

func installProblem(server, code, reason string) error {
	c := problem.ExtensionMissing
	switch code {
	case "extension_untrusted":
		c = problem.ExtensionUntrusted
	case "extension_missing":
		c = problem.ExtensionMissing
	default:
		return fmt.Errorf("server %s: the installation failed: %s", server, reason)
	}
	return extErr(c, "server %s: %s", server, reason)
}

func (o *Ops) warmInstall(ctx context.Context, server string, req wire.WarmInstallRequest) (wire.WarmInstallResponse, error) {
	if o.WarmInstaller == nil {
		return wire.WarmInstallResponse{}, fmt.Errorf("this server cannot install the extensions of Warm-up")
	}
	return o.WarmInstaller.Install(ctx, server, req)
}

// PrepareWarmupInstall reads the switches (the part manual or keeper must be on, rule 1: nothing is created while off), checks the database and
// writes the row of the database as installing. It returns the task input.
func (o *Ops) PrepareWarmupInstall(ctx context.Context, actor, database string, revokePublic bool) (any, error) {
	core := o.Warmup()
	s, err := core.Reader.Read(ctx)
	if err != nil {
		return nil, warmup.UnreadableProblem()
	}
	if !s.PartEnabled(warmup.PartManual) && !s.PartEnabled(warmup.PartKeeper) {
		part := warmup.PartManual
		return nil, warmup.Disabled(s, part)
	}
	if err := o.databaseExists(ctx, database); err != nil {
		return nil, err
	}
	if eng := o.Engine(); eng != nil {
		for _, k := range []string{KindExtensionInstall, KindExtensionUpdate, KindExtensionRemove} {
			if yes, _ := eng.ActiveFor(ctx, k, "extension", database); yes {
				return nil, problem.New(problem.OperationInProgress, "An extension task of the database is running; wait until it has finished.")
			}
		}
	}
	in := warmupInstallInput{Database: database, Servers: o.preloadServers(ctx), Actor: actor, RevokePublic: revokePublic}
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ($1, false, 'installing', $2)
			ON CONFLICT (database_name) DO UPDATE SET state = CASE WHEN kingres_cp.warm_database.enabled THEN kingres_cp.warm_database.state ELSE 'installing' END,
				changed_at = now(), changed_by = EXCLUDED.changed_by`, database, actor)
		return err
	})
	if err != nil {
		return nil, err
	}
	return in, nil
}

func (o *Ops) databaseExists(ctx context.Context, name string) error {
	var ok bool
	err := o.asService(ctx, "postgres", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datname = $1::pg_catalog.name)`, name).Scan(&ok)
	})
	if err != nil {
		return err
	}
	if !ok {
		return problem.New(problem.NotFound, "No such database.")
	}
	return nil
}

// SetWarmupDatabaseOff switches Warm-up off for a database: nothing is removed from it (the extensions and the schema stay). It works while the feature
// is off.
func (o *Ops) SetWarmupDatabaseOff(ctx context.Context, actor, database string) error {
	if err := o.databaseExists(ctx, database); err != nil {
		return err
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ($1, false, 'off', $2)
			ON CONFLICT (database_name) DO UPDATE SET enabled = false, state = 'off', reason = NULL, changed_at = now(), changed_by = EXCLUDED.changed_by`, database, actor)
		return err
	})
}

func (o *Ops) warmInstallDefinitions() []task.Definition {
	return []task.Definition{{
		Kind: KindWarmupInstall,
		Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[warmupInstallInput](in)
			if err != nil {
				return nil, err
			}
			var steps []task.Step
			for _, s := range p.Servers {
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepWarmCheck, s), Interruptible: true, Run: func(ctx context.Context, env *task.Env) error {
					return o.stepWarmInstall(ctx, env, s, "check")
				}})
			}
			for _, s := range p.Servers {
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepWarmCreate, s), Run: func(ctx context.Context, env *task.Env) error {
					return o.stepWarmInstall(ctx, env, s, "create")
				}})
			}
			return append(steps, task.Step{Name: stepWarmRecord, Run: o.stepWarmRecord}), nil
		},
		// A task that ends failed or canceled undoes what it created in the user database (by its mark) and leaves the database off; pg_buffercache of
		// the reading database stays.
		OnFail: func(ctx context.Context, t task.Task) { o.warmInstallUndo(ctx, t) },
		// A cancel before the first create step changes nothing; after it, it undoes the same way (OnFail), so every state is cancellable.
	}}
}

func (o *Ops) stepWarmInstall(ctx context.Context, env *task.Env, server, phase string) error {
	p, err := inputOf[warmupInstallInput](env.Task)
	if err != nil {
		return err
	}
	res, err := o.warmInstall(ctx, server, wire.WarmInstallRequest{Database: p.Database, Phase: phase, TaskID: env.Task.ID, ReadingDatabase: ReadingDatabase, RevokePublic: p.RevokePublic})
	if err != nil {
		return fmt.Errorf("server %s: %w", server, err)
	}
	if res.Code != "" {
		return installProblem(server, res.Code, res.Reason)
	}
	if phase != "create" {
		return nil
	}
	// What this step made is in the audit log, one event per extension and instance; what is there now is recorded at once, per server.
	for _, x := range res.Installed {
		if x.CreatedBySwitch {
			o.auditWarm(ctx, "warmupExtensionInstalled", env.Task, server, p.Database, x)
		}
	}
	raw, _ := json.Marshal(installedRows(server, res.Installed))
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_database SET installed = (SELECT COALESCE(jsonb_agg(e), '[]'::jsonb) FROM jsonb_array_elements(installed) e WHERE e ->> 'serverId' <> $2) || $3::jsonb, install_task_id = $4
			WHERE database_name = $1`, p.Database, server, raw, env.Task.ID)
		return err
	})
}

func installedRows(server string, in []wire.WarmInstalled) []map[string]any {
	out := []map[string]any{}
	for _, x := range in {
		out = append(out, map[string]any{"serverId": server, "instanceId": x.InstanceID, "database": x.Database, "extension": x.Extension, "schema": x.Schema, "version": x.Version, "createdBySwitch": x.CreatedBySwitch, "publicExecute": x.PublicExecute})
	}
	return out
}

func (o *Ops) stepWarmRecord(ctx context.Context, env *task.Env) error {
	p, err := inputOf[warmupInstallInput](env.Task)
	if err != nil {
		return err
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_database SET enabled = true, state = 'on', reason = NULL, install_task_id = $2, changed_at = now() WHERE database_name = $1`, p.Database, env.Task.ID)
		return err
	})
}

// warmInstallUndo runs after a failed or canceled task: the undo on every server, then the row. A database that was already on stays on (a repeated
// switch that fails on one node records the failure and undoes only what that run created).
func (o *Ops) warmInstallUndo(ctx context.Context, t task.Task) {
	p, err := inputOf[warmupInstallInput](t)
	if err != nil {
		return
	}
	for _, s := range p.Servers {
		res, err := o.warmInstall(ctx, s, wire.WarmInstallRequest{Database: p.Database, Phase: "undo", TaskID: t.ID})
		if err != nil && o.Log != nil {
			o.Log.Warn("warm-up: the undo of the install failed", "server", s, "error", err)
		}
		for _, x := range res.Installed {
			if x.Removed {
				o.auditWarm(ctx, "warmupExtensionRemoved", t, s, p.Database, x)
			}
		}
	}
	reason := "failed"
	if t.Error != nil && t.Error.Message != "" {
		reason = t.Error.Message
	}
	_ = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_database SET state = CASE WHEN enabled THEN state ELSE 'failed' END, reason = $2, changed_at = now() WHERE database_name = $1`, p.Database, clip(reason))
		return err
	})
}

// auditWarm writes the event of an extension that the task created or that its undo dropped: one per extension and instance, with the database, the schema
// and the instance (M12). The actor is the role that switched the database on; the source is system, as for the standby events.
func (o *Ops) auditWarm(ctx context.Context, action string, t task.Task, server, database string, x wire.WarmInstalled) {
	if o.Audit == nil {
		return
	}
	id := t.ID
	o.Audit(context.WithoutCancel(ctx), audit.Event{Actor: t.CreatedBy, Source: "system", Action: action, ResourceType: "database", ResourceID: database,
		Outcome: audit.OutcomeSuccess, TaskID: &id,
		Details: map[string]any{"server": server, "instance": x.InstanceID, "database": x.Database, "extension": x.Extension, "schema": x.Schema, "version": x.Version, "taskId": t.ID}})
}

// StartTaskHeld submits a task and claims it in one step that the poll loop of the engine cannot interleave with (SubmitHeld), and runs it in a goroutine
// of its own (design section 9, point 1): a task of the phase never runs through the poll loop, which runs one claimed task to its end before it
// claims the next. The record of the task and its claim are one step, so the task is never seen pending by a loop that would run its steps on its own.
func (o *Ops) StartTaskHeld(ctx context.Context, kind, subjType, subjID string, input any, actor string) (task.Task, error) {
	eng := o.Engine()
	if eng == nil {
		return task.Task{}, problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	}
	t, run, err := eng.SubmitHeld(ctx, kind, task.Subject{Type: subjType, ID: subjID}, input, actor)
	if err != nil {
		var x *task.ExcludedError
		if errors.As(err, &x) {
			return t, x.Problem()
		}
		return t, err
	}
	go func() {
		// The marker says "run by the goroutine of the phase" (design section 9, point 2): a long step that finds none was claimed by the poll loop.
		bg := withDetached(o.bg())
		if err := run(bg, nil); err != nil && o.Log != nil {
			o.Log.Warn("a held task ended with an error", "kind", kind, "task", t.ID, "error", err)
		}
	}()
	return t, nil
}
