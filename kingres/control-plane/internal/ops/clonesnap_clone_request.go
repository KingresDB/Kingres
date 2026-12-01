// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// CloneDatabase is cloneDatabase (POST /databases/{name}/clone): the checks of 10.1 in the order of the answers they give, then the task database.clone. With req.Snapshot set it
// is cloneDatabaseFromSnapshot (12.5): the same checks, no confirmation of a closure because nothing is closed, and the plan of the snapshot.
func (o *Ops) CloneDatabase(ctx context.Context, req clonesnap.CloneRequest, actor string) (task.Task, error) {
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return task.Task{}, err
	}
	if !s.Clone.Enabled {
		return task.Task{}, problem.New(problem.CloneSnapshotDisabled, "Clone is turned off. An administrator turns it on in the settings of clone and snapshot (clone.enabled).")
	}
	names, err := o.databaseNames(ctx)
	if err != nil {
		return task.Task{}, err
	}
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	if !dbNameRE.MatchString(req.Source) || protectedDB[req.Source] || !have[req.Source] {
		return task.Task{}, problem.New(problem.NotFound, "The database does not exist.")
	}
	if req.Mode == "" {
		req.Mode = clonesnap.ModeData
	}
	var bad []problem.FieldError
	if !dbNameRE.MatchString(req.Name) || protectedDB[req.Name] || importdb.HasPrefix(req.Name) {
		bad = append(bad, field("/name", "must be a database name that is not a protected name and does not start with a private prefix", "invalid"))
	}
	if req.Mode != clonesnap.ModeData && req.Mode != clonesnap.ModeStructure {
		bad = append(bad, field("/mode", "must be data or structure", "invalid"))
	}
	if req.Strategy == "" {
		req.Strategy = "auto"
	}
	if req.Strategy != "auto" && req.Strategy != clonesnap.StrategyFileCopy && req.Strategy != clonesnap.StrategyWalLog {
		bad = append(bad, field("/strategy", "must be auto, fileCopy or walLog", "invalid"))
	}
	if req.ConnectionLimit != nil && *req.ConnectionLimit < -1 {
		bad = append(bad, field("/connectionLimit", "must be -1 or more", "invalid"))
	}
	if !req.AcknowledgeClosure && req.Snapshot == 0 {
		bad = append(bad, field("/acknowledgeClosure", "must be true: the source is closed while it is copied", "required"))
	}
	owner := req.Owner
	if owner == "" {
		owner = actor
	}
	if len(bad) == 0 {
		var exists bool
		if err := o.asServiceRO(ctx, "postgres", func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1::pg_catalog.text)`, owner).Scan(&exists)
		}); err != nil {
			return task.Task{}, err
		}
		if !exists {
			bad = append(bad, field("/owner", "the role does not exist", "invalid"))
		}
	}
	if len(bad) > 0 {
		return task.Task{}, problem.Validation("The request is invalid.", bad...)
	}
	// The copy runs as the service role, so this is the one check that stops a role from copying a database it could not read (P7).
	var allowed bool
	if err := o.asServiceRO(ctx, "postgres", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce((SELECT r.rolsuper OR (r.rolcreatedb AND pg_catalog.pg_has_role(r.oid, d.datdba, 'USAGE') AND pg_catalog.pg_has_role(r.oid, o.oid, 'USAGE'))
			FROM pg_catalog.pg_roles r, pg_catalog.pg_database d, pg_catalog.pg_roles o WHERE r.rolname = $1::pg_catalog.text AND d.datname = $2::pg_catalog.text::pg_catalog.name AND o.rolname = $3::pg_catalog.text), false)`,
			actor, req.Source, owner).Scan(&allowed)
	}); err != nil {
		return task.Task{}, err
	}
	if !allowed {
		return task.Task{}, problem.New(problem.Forbidden, "The role is not the owner of the database (it must be a superuser, or be able to act as the owner and have CREATEDB).")
	}
	if have[req.Name] {
		return task.Task{}, problem.New(problem.AlreadyExists, "A database of this name exists.")
	}
	from := ""
	if req.Snapshot != 0 {
		from = strconv.FormatInt(req.Snapshot, 10)
	}
	plan, err := o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: req.Source, Mode: req.Mode, From: from, Strategy: req.Strategy, skipLimit: true})
	if err != nil {
		return task.Task{}, err
	}
	if len(plan.Refusals) > 0 {
		r := plan.Refusals[0]
		return task.Task{}, problem.New(problem.Code(r.Code), r.Detail)
	}
	if req.Snapshot == 0 && plan.Closure.EstimatedSeconds > 2*int64(req.ExpectedClosedSecondsMax) && plan.Closure.EstimatedSeconds > 0 {
		return task.Task{}, problem.New(problem.PlanChanged, fmt.Sprintf("The closed time is now estimated at %d seconds and the request confirmed %d: ask for the plan again.", plan.Closure.EstimatedSeconds, req.ExpectedClosedSecondsMax))
	}
	nonce, err := newNonce()
	if err != nil {
		return task.Task{}, err
	}
	in := cloneInput{
		closureInput: closureInput{Database: req.Name, Source: req.Source, Nonce: nonce, Reason: clonesnap.ReasonClone},
		Mode:         req.Mode, Owner: owner, CopyGrants: req.CopyGrants == nil || *req.CopyGrants, CopySettings: req.CopySettings == nil || *req.CopySettings,
		ConnLimit: req.ConnectionLimit, Actor: actor, ExpectedClose: req.ExpectedClosedSecondsMax, Snapshot: req.Snapshot,
	}
	for _, sv := range plan.Servers {
		in.Servers = append(in.Servers, sv.ServerID)
		for _, i := range sv.Instances {
			if i.Role == clonesnap.RolePrimary {
				in.Choices = append(in.Choices, cloneChoice{Group: i.GroupID, Server: sv.ServerID, Instance: int(i.InstanceID), Strategy: i.Strategy, Method: i.Method})
			}
		}
	}
	if len(in.Choices) == 0 {
		return task.Task{}, problem.New(problem.Unprocessable, "The plan names no primary instance.")
	}
	var open bool
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.database_setting WHERE database_name = $1)`, req.Name).Scan(&open)
	}); err != nil {
		return task.Task{}, err
	}
	if open {
		return task.Task{}, problem.New(problem.AlreadyExists, "A database of this name is registered.")
	}
	return o.StartTask(ctx, KindDatabaseClone, "database", req.Name, in, actor)
}
