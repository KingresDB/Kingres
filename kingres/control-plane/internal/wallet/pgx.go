// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package wallet

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The tables of the workload. transfers is keyed by (from_wallet, ref): on a distributed system it is distributed by from_wallet and colocated with the
// wallets, so the key holds the distribution column and the unique reference is enforced where the transfer starts. The check reads the whole table and
// looks for a reference that appears twice anywhere.
const schema = `
DROP TABLE IF EXISTS transfers;
DROP TABLE IF EXISTS wallets;
CREATE TABLE wallets (id bigint PRIMARY KEY, balance bigint NOT NULL);
CREATE TABLE transfers (ref text NOT NULL, from_wallet bigint NOT NULL, to_wallet bigint NOT NULL, amount bigint NOT NULL, PRIMARY KEY (from_wallet, ref));
`

// Setup creates and loads the tables. distributed makes them distributed tables (S3 and S4); buckets 0 keeps the default bucket count.
func Setup(ctx context.Context, dsn string, wallets int, initial int64, distributed bool, buckets int) error {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	if _, err = c.Exec(ctx, schema); err != nil {
		return err
	}
	if distributed {
		bc := ""
		if buckets > 0 {
			bc = fmt.Sprintf(", bucket_count => %d", buckets)
		}
		if _, err = c.Exec(ctx, "SELECT kingres.create_distributed_table('wallets', 'id'"+bc+")"); err != nil {
			return err
		}
		if _, err = c.Exec(ctx, "SELECT kingres.create_distributed_table('transfers', 'from_wallet', colocate_with => 'wallets')"); err != nil {
			return err
		}
	}
	_, err = c.Exec(ctx, "INSERT INTO wallets SELECT g, $1 FROM generate_series(1, $2::bigint) g", initial, wallets)
	return err
}

type pgxConn struct{ c *pgx.Conn }

// PgxDialer returns a Dialer for one connection string.
func PgxDialer(dsn string) Dialer {
	return func(ctx context.Context) (Conn, error) {
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return nil, err
		}
		return &pgxConn{c}, nil
	}
}

func (p *pgxConn) Transfer(ctx context.Context, ref string, from, to, amount int64) error {
	tx, err := p.c.Begin(ctx)
	if err != nil {
		return err
	}
	// the lower id first: two transfers on the same pair in opposite directions never wait for each other in a cycle
	lo, hi, dlo, dhi := from, to, -amount, amount
	if lo > hi {
		lo, hi, dlo, dhi = to, from, amount, -amount
	}
	for _, s := range []struct{ id, d int64 }{{lo, dlo}, {hi, dhi}} {
		if _, err = tx.Exec(ctx, "UPDATE wallets SET balance = balance + $1 WHERE id = $2", s.d, s.id); err != nil {
			rollback(tx)
			return err
		}
	}
	if _, err = tx.Exec(ctx, "INSERT INTO transfers (ref, from_wallet, to_wallet, amount) VALUES ($1, $2, $3, $4)", ref, from, to, amount); err != nil {
		rollback(tx)
		return err
	}
	return tx.Commit(ctx)
}

func rollback(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = tx.Rollback(ctx)
}

func (p *pgxConn) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return p.c.Close(ctx)
}

// ReadBack reads the wallets and the transfers in ONE REPEATABLE READ READ ONLY transaction, so that a commit that lands between the two reads (a late
// unknown attempt, a resumed primary, a bucket move) cannot make the total or a balance disagree with the transfers. On a distributed table the snapshot is
// the one the system gives (per shard group); the caller reads a second time after a pause there and reports both. The caller retries while the system recovers.
func ReadBack(ctx context.Context, dsn string) ([]Row, map[int64]int64, error) {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, nil, err
	}
	defer c.Close(ctx)
	tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, err
	}
	defer rollback(tx)
	rs, err := tx.Query(ctx, "SELECT id, balance FROM wallets")
	if err != nil {
		return nil, nil, err
	}
	bal := map[int64]int64{}
	for rs.Next() {
		var id, b int64
		if err := rs.Scan(&id, &b); err != nil {
			return nil, nil, err
		}
		bal[id] = b
	}
	if err := rs.Err(); err != nil {
		return nil, nil, err
	}
	rs2, err := tx.Query(ctx, "SELECT ref, from_wallet, to_wallet, amount FROM transfers")
	if err != nil {
		return nil, nil, err
	}
	var rows []Row
	for rs2.Next() {
		var r Row
		if err := rs2.Scan(&r.Ref, &r.From, &r.To, &r.Amount); err != nil {
			return nil, nil, err
		}
		rows = append(rows, r)
	}
	if err := rs2.Err(); err != nil {
		return nil, nil, err
	}
	return rows, bal, nil
}
