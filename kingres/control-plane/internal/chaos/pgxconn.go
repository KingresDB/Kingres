// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// The PostgreSQL implementation of Conn: a register table
// bench_reg(k text primary key, v bigint). The connection string may name
// several hosts and target_session_attrs (P5); pgx reads them.

// RegisterSchema is the table of the register workload.
const RegisterSchema = `CREATE TABLE IF NOT EXISTS bench_reg (k text PRIMARY KEY, v bigint NOT NULL)`

// PgxSetup creates the register table.
func PgxSetup(ctx context.Context, dsn string) error {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	_, err = c.Exec(ctx, RegisterSchema)
	return err
}

// PgxDialer returns a Dialer for dsn.
func PgxDialer(dsn string) Dialer {
	return func(ctx context.Context) (Conn, error) {
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return nil, err
		}
		return &pgxConn{c}, nil
	}
}

type pgxConn struct{ c *pgx.Conn }

func (p *pgxConn) Read(ctx context.Context, key string) (int64, error) {
	var v int64
	err := p.c.QueryRow(ctx, `SELECT v FROM bench_reg WHERE k = $1`, key).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return v, err
}

func (p *pgxConn) Write(ctx context.Context, key string, v int64) error {
	_, err := p.c.Exec(ctx, `INSERT INTO bench_reg (k, v) VALUES ($1, $2) ON CONFLICT (k) DO UPDATE SET v = EXCLUDED.v`, key, v)
	return err
}

func (p *pgxConn) Close() error { return p.c.Close(context.Background()) }
