// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// CopySpec is one table to copy.
type CopySpec struct {
	// Source is the table on the source; Columns the columns to read, in the order the target's COPY takes them.
	SourceSchema, SourceName string
	// Target is the table on the cluster.
	TargetSchema, TargetName string
	Columns                  []string
	// FenceTerm is the term of the progress row that this copy was made under (0: no fence). The copy refuses to start, and rolls back before it commits, when the row
	// holds another term: a newer run has taken the transfer, and a copy of an old run must not write beside it (review, the fence of the copy).
	FenceTerm int64
}

// ErrNotRoleSession is returned when the session that would write the rows is not a login of the requesting role.
var ErrNotRoleSession = errors.New("intransfer: the session of the copy is not a login of the requesting role")

// ErrCopyFenced is returned when the term of the progress row is not the one the copy was made under.
var ErrCopyFenced = errors.New("intransfer: the copy is fenced by a newer run")

// CopyResult is what a copy of a table gives to the stream: its consistent point, below which the stream's changes of the table are skipped (livetransfer.Decide).
type CopyResult struct {
	CopyLSN pgoutput.LSN
	Rows    int64
}

// Target is a session on the coordinator: a login of the requesting role for the rows (so that whatever the table runs, it runs with the rights of that role, and the
// router sends the rows to their groups), and a service session for the fence.
type Target interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	PgConn() *pgconn.PgConn
}

// CopyTable copies one table. On a replication connection to the source it opens a repeatable-read read-only transaction, makes a temporary slot with SNAPSHOT 'use'
// (which fixes the snapshot of the transaction and returns the table's consistent point), and streams COPY ... TO STDOUT into COPY ... FROM STDIN on dst, a login of
// the requesting role, in one cluster transaction. The cluster transaction commits only when the whole table was read; a failure rolls it back and the table is copied
// again. fence is a service session on the coordinator (nil only without a fence). n numbers the copier (the slot name), role is the requesting role.
func CopyTable(ctx context.Context, src *pgconn.PgConn, dst, fence Target, transferID int64, n int, role string, spec CopySpec) (CopyResult, error) {
	var res CopyResult
	own, err := dst.PgConn().Exec(ctx, "SELECT session_user").ReadAll()
	if err != nil {
		return res, err
	}
	if len(own) != 1 || len(own[0].Rows) != 1 || string(own[0].Rows[0][0]) != role {
		return res, ErrNotRoleSession
	}
	if spec.FenceTerm > 0 && fence == nil {
		return res, errors.New("intransfer: a fenced copy needs a service session")
	}
	cols := make([]string, len(spec.Columns))
	for i, c := range spec.Columns {
		id, err := sqlx.NewIdent(c)
		if err != nil {
			return res, err
		}
		cols[i] = id.String()
	}
	sq, err := sqlx.QualifiedIdent(spec.SourceSchema, spec.SourceName)
	if err != nil {
		return res, err
	}
	tq, err := sqlx.QualifiedIdent(spec.TargetSchema, spec.TargetName)
	if err != nil {
		return res, err
	}
	slotCmd, err := livetransfer.CreateCopySlotCommand(transferID, n)
	if err != nil {
		return res, err
	}
	if _, err := src.Exec(ctx, "BEGIN READ ONLY ISOLATION LEVEL REPEATABLE READ").ReadAll(); err != nil {
		return res, err
	}
	defer func() { _, _ = src.Exec(context.WithoutCancel(ctx), "ROLLBACK").ReadAll() }()
	rs, err := src.Exec(ctx, slotCmd).ReadAll()
	if err != nil {
		return res, err
	}
	if len(rs) == 0 || len(rs[0].Rows) != 1 || len(rs[0].Rows[0]) < 2 {
		return res, errors.New("intransfer: the copy slot returned no consistent point")
	}
	lsn, err := pgoutput.ParseLSN(string(rs[0].Rows[0][1]))
	if err != nil {
		return res, err
	}
	res.CopyLSN = lsn
	if _, err := dst.Exec(ctx, "BEGIN"); err != nil {
		return res, err
	}
	rollback := func() { _, _ = dst.Exec(context.WithoutCancel(ctx), "ROLLBACK") }
	if spec.FenceTerm > 0 {
		// before anything is read from the source: a copy of an old run does not even start
		rs, err := fence.PgConn().Exec(ctx, fmt.Sprintf("SELECT 1 FROM kingres_transfer.progress WHERE transfer_id = %d AND term = %d", transferID, spec.FenceTerm)).ReadAll()
		if err != nil {
			rollback()
			return res, err
		}
		if len(rs) == 0 || len(rs[0].Rows) != 1 {
			rollback()
			return res, ErrCopyFenced
		}
	}
	if _, err := dst.Exec(ctx, "SET LOCAL statement_timeout = 0"); err != nil {
		rollback()
		return res, err
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := src.CopyTo(ctx, pw, "COPY (SELECT "+strings.Join(cols, ", ")+" FROM "+sq.String()+") TO STDOUT")
		pw.CloseWithError(err)
		done <- err
	}()
	tag, cerr := dst.PgConn().CopyFrom(ctx, pr, "COPY "+tq.String()+" ("+strings.Join(cols, ", ")+") FROM STDIN")
	pr.CloseWithError(cerr)
	rerr := <-done
	if cerr != nil || rerr != nil {
		rollback()
		return res, fmt.Errorf("intransfer: copy of %s: %w", sq, errors.Join(cerr, rerr))
	}
	res.Rows = tag.RowsAffected()
	if spec.FenceTerm > 0 {
		// the service session takes the row lock of the progress row and holds it until the rows are committed, so a newer run cannot take the transfer in between
		if _, err := fence.Exec(ctx, "BEGIN"); err != nil {
			rollback()
			return res, err
		}
		defer func() { _, _ = fence.Exec(context.WithoutCancel(ctx), "ROLLBACK") }()
		rs, err := fence.PgConn().Exec(ctx, fmt.Sprintf("UPDATE kingres_transfer.progress SET term = term WHERE transfer_id = %d AND term = %d", transferID, spec.FenceTerm)).ReadAll()
		if err != nil {
			rollback()
			return res, err
		}
		if len(rs) == 0 || rs[0].CommandTag.RowsAffected() != 1 {
			rollback()
			return res, ErrCopyFenced
		}
	}
	if _, err := dst.Exec(ctx, "COMMIT"); err != nil {
		rollback()
		return res, err
	}
	return res, nil
}

// compile-time check: a *pgx.Conn is a Target
var _ Target = (*pgx.Conn)(nil)
