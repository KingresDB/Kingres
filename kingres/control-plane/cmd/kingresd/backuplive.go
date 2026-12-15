// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// liveConn is the part of a connection that the name checks use.
type liveConn interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Close(ctx context.Context) error
}

// liveNames answers the question "is this name taken" for the plan and the start of a restore of a table or a database (service.Live). Without it the plan cannot refuse a
// taken name and only the last step of the run does, after the download.
type liveNames struct {
	// open connects to the named database of the instance that this server's service connection reaches.
	open func(ctx context.Context, database string) (liveConn, error)
}

// DatabaseExists says whether a database of this name is in the cluster.
func (l liveNames) DatabaseExists(ctx context.Context, name string) (bool, error) {
	c, err := l.open(ctx, "postgres")
	if err != nil {
		return false, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var ok bool
	err = c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datname = $1)`, name).Scan(&ok)
	return ok, err
}

// TableExists says whether a relation of this schema and name is in the database. A name is taken by any relation (a table, a view, a sequence), as CREATE TABLE sees it. A
// database that is not there holds no such name: the run refuses a restore into it, and the plan leaves that to it.
func (l liveNames) TableExists(ctx context.Context, database, schema, table string) (bool, error) {
	c, err := l.open(ctx, database)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "3D000" { // invalid_catalog_name
			return false, nil
		}
		return false, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var ok bool
	err = c.QueryRow(ctx, `SELECT pg_catalog.to_regclass($1) IS NOT NULL`, pgx.Identifier{schema, table}.Sanitize()).Scan(&ok)
	return ok, err
}
