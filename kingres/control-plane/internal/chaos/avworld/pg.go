// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// pgDB is a DB over a pgx connection (simple protocol, literal statements).
type pgDB struct{ c *pgx.Conn }

func (d *pgDB) Exec(ctx context.Context, sql string) error {
	_, err := d.c.Exec(ctx, sql)
	return err
}

func (d *pgDB) Ints(ctx context.Context, sql string) ([]int64, error) {
	rows, err := d.c.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (d *pgDB) Pairs(ctx context.Context, sql string) ([][2]int64, error) {
	rows, err := d.c.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]int64
	for rows.Next() {
		var a, b int64
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		out = append(out, [2]int64{a, b})
	}
	return out, rows.Err()
}

func (d *pgDB) Close() { _ = d.c.Close(context.Background()) }

// connect opens a connection to the instance at 127.0.0.1:port as the service
// role of its node.
func connect(ctx context.Context, port int, password, db string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return nil, err
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password = "127.0.0.1", uint16(port), db, "kingresd", password //nolint:gosec // the port of a node of this run
	cfg.TLSConfig, cfg.Fallbacks, cfg.ConnectTimeout = nil, nil, 3*time.Second
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	return pgx.ConnectConfig(ctx, cfg)
}

// regDialer is the chaos.Dialer of the register table, one entry point after
// the other (the register is a distributed table, any node coordinates).
func regDialer(ports []int, passwords []string, db string) chaos.Dialer {
	var next atomic.Int64
	return func(ctx context.Context) (chaos.Conn, error) {
		i := int(next.Add(1)) % len(ports)
		c, err := connect(ctx, ports[i], passwords[i], db)
		if err != nil {
			return nil, &chaos.NotSentError{Err: err}
		}
		return &regConn{c}, nil
	}
}

type regConn struct{ c *pgx.Conn }

func (r *regConn) Read(ctx context.Context, key string) (int64, error) {
	var v int64
	err := r.c.QueryRow(ctx, `SELECT v FROM public.bench_reg WHERE k = $1`, key).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return v, err
}

func (r *regConn) Write(ctx context.Context, key string, v int64) error {
	_, err := r.c.Exec(ctx, `INSERT INTO public.bench_reg (k, v) VALUES ($1, $2) ON CONFLICT (k) DO UPDATE SET v = EXCLUDED.v`, key, v)
	return err
}

func (r *regConn) Close() error { return r.c.Close(context.Background()) }

func portOf(hostport string) (int, error) {
	i := strings.LastIndex(hostport, ":")
	if i < 0 {
		return 0, errors.New("not a host:port: " + hostport)
	}
	return strconv.Atoi(hostport[i+1:])
}
