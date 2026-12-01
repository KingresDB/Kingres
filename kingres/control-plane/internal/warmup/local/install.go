// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// SchemaName is the schema of the two extensions: owned by the service role, with no CREATE and no USAGE for anyone else, so that it passes the trust
// check and a user cannot reach the functions (design section 14).
const SchemaName = "kingres_warmup"

// Install is POST /warmup/install on this server: the phases of the task warmup.install on the primary instances that hold the database (a standby
// receives the extension from its primary). An existing installation is not taken over unless it passes the trust check (then it is used as it is and
// CreatedBySwitch is false); one that fails it is extension_untrusted and nothing is created. Nothing here is behind the switches: the leader read them
// before it started the task, and a task that has begun is brought to its end or its undo (rule 1, point 4).
func (s *Server) Install(ctx context.Context, req wire.WarmInstallRequest) wire.WarmInstallResponse {
	var out wire.WarmInstallResponse
	for _, ref := range s.Instances.List() {
		if ref.Role != "primary" {
			continue
		}
		if err := s.installOne(ctx, ref, req, &out); err != nil {
			out.InstanceID = ref.ID
			out.Code, out.Reason = installCode(err), err.Error()
			return out
		}
	}
	return out
}

func installCode(err error) string {
	switch {
	case errors.Is(err, ErrExtensionUntrusted):
		return "extension_untrusted"
	case errors.Is(err, ErrExtensionMissing):
		return "extension_missing"
	}
	return "failed"
}

func mark(taskID int64) string { return "kingres warmup.install " + strconv.FormatInt(taskID, 10) }

func (s *Server) installOne(ctx context.Context, ref InstanceRef, req wire.WarmInstallRequest, out *wire.WarmInstallResponse) error {
	if req.Phase != "check" && req.Phase != "create" && req.Phase != "undo" {
		return fmt.Errorf("unknown phase")
	}
	targets := []struct{ db, ext string }{{req.Database, "pg_prewarm"}}
	if req.ReadingDatabase != "" && req.Phase != "undo" {
		targets = append(targets, struct{ db, ext string }{req.ReadingDatabase, "pg_buffercache"})
	}
	for _, t := range targets {
		c, err := s.Instances.Open(ctx, ref, t.db, Install, 5*time.Second, time.Minute)
		if err != nil {
			if t.db == req.Database {
				return nil // the instance does not hold the database (or cannot be reached: the leader reads it back)
			}
			return fmt.Errorf("the reading database cannot be opened")
		}
		err = func() error {
			defer func() { _ = c.Close(ctx) }()
			var held bool
			if err := c.QueryRow(ctx, `SELECT pg_catalog.current_database() = $1::pg_catalog.text`, t.db).Scan(&held); err != nil || !held {
				return err
			}
			switch req.Phase {
			case "check":
				return checkInstall(ctx, c, t.ext, t.db, ref.ID, out)
			case "create":
				return createInstall(ctx, c, t.ext, t.db, req.TaskID, ref.ID, out)
			default:
				return undoInstall(ctx, c, t.ext, t.db, req.TaskID, ref.ID, out)
			}
		}()
		if err != nil {
			return err
		}
	}
	return nil
}

func available(ctx context.Context, q Querier, ext string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_available_extensions WHERE name = $1::pg_catalog.name)`, ext).Scan(&ok)
	return ok, err
}

// checkInstall: an existing installation passes the trust check or is refused; a missing one needs the package and a schema that the pre-install
// check accepts.
func checkInstall(ctx context.Context, q Querier, ext, db string, id int, out *wire.WarmInstallResponse) error {
	rs, err := extguard.VerifyAll(ctx, q, ext)
	if err != nil {
		return err
	}
	r := rs[0].Info
	if rs[0].Err != nil {
		var ue *extguard.UntrustedError
		if errors.As(rs[0].Err, &ue) {
			return &UntrustedReason{Extension: ext, Reason: string(ue.Reason)}
		}
		return rs[0].Err
	}
	if r.Present {
		out.Installed = append(out.Installed, wire.WarmInstalled{InstanceID: id, Database: db, Extension: ext, Schema: r.Schema, Version: r.Version})
		return nil
	}
	ok, err := available(ctx, q, ext)
	if err != nil {
		return err
	}
	if !ok {
		return errors.Join(ErrExtensionMissing, fmt.Errorf("the package of %s is not on this server", ext))
	}
	if err := extguard.PreInstall(ctx, q, ext, SchemaName); err != nil {
		var ue *extguard.UntrustedError
		if errors.As(err, &ue) {
			return &UntrustedReason{Extension: ext, Reason: string(ue.Reason)}
		}
		return err
	}
	return nil
}

// createInstall makes the schema and the extension in one transaction of its own, with the pre-install check repeated inside it and a plain CREATE
// SCHEMA (never IF NOT EXISTS), so that a schema made between the check and the create fails the step instead of being used. The schema carries the
// mark of the task: a repeated create that finds its own mark succeeds without creating again.
func createInstall(ctx context.Context, c Conn, ext, db string, taskID int64, id int, out *wire.WarmInstallResponse) error {
	if rs, err := extguard.VerifyAll(ctx, c, ext); err == nil && rs[0].Err == nil && rs[0].Info.Present {
		var comment *string
		_ = c.QueryRow(ctx, `SELECT pg_catalog.obj_description(n.oid, 'pg_namespace'::pg_catalog.name) FROM pg_catalog.pg_namespace n WHERE n.nspname = $1::pg_catalog.name`, rs[0].Info.Schema).Scan(&comment)
		own := comment != nil && *comment == mark(taskID)
		out.Installed = append(out.Installed, wire.WarmInstalled{InstanceID: id, Database: db, Extension: ext, Schema: rs[0].Info.Schema, Version: rs[0].Info.Version, CreatedBySwitch: own})
		return nil
	} else if err == nil && rs[0].Err != nil {
		var ue *extguard.UntrustedError
		if errors.As(rs[0].Err, &ue) {
			return &UntrustedReason{Extension: ext, Reason: string(ue.Reason)}
		}
	}
	ok, err := available(ctx, c, ext)
	if err != nil {
		return err
	}
	if !ok {
		return errors.Join(ErrExtensionMissing, fmt.Errorf("the package of %s is not on this server", ext))
	}
	tx, err := beginTx(ctx, c)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := extguard.PreInstall(ctx, tx, ext, SchemaName); err != nil {
		var ue *extguard.UntrustedError
		if errors.As(err, &ue) {
			return &UntrustedReason{Extension: ext, Reason: string(ue.Reason)}
		}
		return err
	}
	schema := Quote(SchemaName)
	// The reading database holds pg_buffercache in a schema of the same name; the schema may already exist there (made by the first switch of any
	// database): then it must be ours (the pre-install check accepted it) and only the extension is added.
	var schemaExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = $1::pg_catalog.name)`, SchemaName).Scan(&schemaExists); err != nil {
		return err
	}
	stmts := []string{}
	if !schemaExists {
		stmts = append(stmts, `CREATE SCHEMA `+schema, `COMMENT ON SCHEMA `+schema+` IS '`+mark(taskID)+`'`)
	}
	stmts = append(stmts, `CREATE EXTENSION `+ext+` SCHEMA `+schema)
	for _, q := range stmts {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	if ext == "pg_prewarm" {
		if _, err := tx.Exec(ctx, `REVOKE EXECUTE ON FUNCTION `+schema+`.pg_prewarm(regclass, text, text, bigint, bigint), `+schema+`.autoprewarm_start_worker(), `+schema+`.autoprewarm_dump_now() FROM PUBLIC`); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	var ver string
	_ = c.QueryRow(ctx, `SELECT extversion::pg_catalog.text FROM pg_catalog.pg_extension WHERE extname = $1::pg_catalog.name`, ext).Scan(&ver)
	out.Installed = append(out.Installed, wire.WarmInstalled{InstanceID: id, Database: db, Extension: ext, Schema: SchemaName, Version: ver, CreatedBySwitch: true})
	return nil
}

// undoInstall drops what this task created in the user database, and only that: a schema that carries the mark of this task. pg_buffercache of the
// reading database is never undone (it is shared by every database of the instance).
func undoInstall(ctx context.Context, c Conn, ext, db string, taskID int64, id int, out *wire.WarmInstallResponse) error {
	var comment *string
	err := c.QueryRow(ctx, `SELECT pg_catalog.obj_description(n.oid, 'pg_namespace'::pg_catalog.name) FROM pg_catalog.pg_namespace n WHERE n.nspname = $1::pg_catalog.name`, SchemaName).Scan(&comment)
	if errors.Is(err, pgx.ErrNoRows) || comment == nil || !strings.EqualFold(*comment, mark(taskID)) {
		return nil
	}
	if err != nil {
		return err
	}
	schema := Quote(SchemaName)
	tx, err := beginTx(ctx, c)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `DROP EXTENSION IF EXISTS `+ext); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DROP SCHEMA `+schema); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	out.Installed = append(out.Installed, wire.WarmInstalled{InstanceID: id, Database: db, Extension: ext, Schema: SchemaName, Removed: true})
	return nil
}

// txConn is a transaction of a session of the phase.
type txConn interface {
	Querier
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// beginTx starts a transaction on the connection; the connection of the cluster service and the one of the tests are both pgx connections.
func beginTx(ctx context.Context, c Conn) (txConn, error) {
	if b, ok := c.(interface {
		Begin(ctx context.Context) (pgx.Tx, error)
	}); ok {
		return b.Begin(ctx)
	}
	return nil, fmt.Errorf("the session cannot begin a transaction")
}
