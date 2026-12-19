// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
)

// ConnectReplication opens a replication connection to a source's database (replication=database: the replication commands and plain SQL on one connection). connString is
// a libpq URL or key/value string without the replication parameter.
func ConnectReplication(ctx context.Context, connString string) (*pgconn.PgConn, error) {
	cfg, err := pgconn.ParseConfig(connString)
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["replication"] = "database"
	// the text of a value is written with the formats of the session that decodes (R17): the same on every transfer
	cfg.RuntimeParams["TimeZone"], cfg.RuntimeParams["DateStyle"], cfg.RuntimeParams["extra_float_digits"], cfg.RuntimeParams["bytea_output"] = "UTC", "ISO", "3", "hex"
	return pgconn.ConnectConfig(ctx, cfg)
}

// Receiver is the stream of the main slot: it implements cce/pgnative.Messages over a replication connection. It answers the keepalives of the walsender and
// reports to the slot only what Ack names (the slot advances only to a position whose cluster transaction committed, rule R9).
type Receiver struct {
	conn *pgconn.PgConn
	dec  *pgoutput.Decoder

	mu       sync.Mutex // the writes: Ack comes from the applier's goroutine while Next waits in a read
	received pgoutput.LSN
	flushed  pgoutput.LSN
}

// NewReceiver wraps a replication connection that has no stream yet.
func NewReceiver(conn *pgconn.PgConn) *Receiver {
	return &Receiver{conn: conn, dec: pgoutput.NewDecoder()}
}

// Start sends START_REPLICATION (livetransfer.StartReplicationCommand) and waits for the server to enter the copy-both mode.
func (r *Receiver) Start(ctx context.Context, command string) error {
	fe := r.conn.Frontend()
	fe.SendQuery(&pgproto3.Query{String: command})
	if err := fe.Flush(); err != nil {
		return err
	}
	for {
		msg, err := r.conn.ReceiveMessage(ctx)
		if err != nil {
			return err
		}
		switch m := msg.(type) {
		case *pgproto3.CopyBothResponse:
			return nil
		case *pgproto3.ErrorResponse:
			return pgconn.ErrorResponseToPgError(m)
		case *pgproto3.NoticeResponse, *pgproto3.ParameterStatus:
		default:
			return fmt.Errorf("intransfer: unexpected %T after START_REPLICATION", msg)
		}
	}
}

// Next implements pgnative.Messages: a decoded message with the WAL end of its XLogData, or nil and the WAL end of a keepalive.
func (r *Receiver) Next(ctx context.Context) (pgoutput.Message, pgoutput.LSN, error) {
	for {
		raw, err := r.conn.ReceiveMessage(ctx)
		if err != nil {
			return nil, 0, err
		}
		switch m := raw.(type) {
		case *pgproto3.CopyData:
			rm, err := pgoutput.ParseCopyData(m.Data)
			if err != nil {
				return nil, 0, err
			}
			switch v := rm.(type) {
			case pgoutput.XLogData:
				msg, err := r.dec.Decode(v.Data)
				if err != nil {
					return nil, 0, err
				}
				r.mu.Lock()
				if v.WALStart > r.received {
					r.received = v.WALStart
				}
				r.mu.Unlock()
				return msg, v.WALEnd, nil
			case pgoutput.Keepalive:
				if v.ReplyRequested {
					if err := r.status(false); err != nil {
						return nil, 0, err
					}
				}
				return nil, v.WALEnd, nil
			}
		case *pgproto3.ErrorResponse:
			return nil, 0, pgconn.ErrorResponseToPgError(m)
		case *pgproto3.CopyDone, *pgproto3.CommandComplete, *pgproto3.ReadyForQuery:
			return nil, 0, errors.New("intransfer: the source ended the stream")
		}
	}
}

// Ack implements pgnative.Messages: everything up to lsn is committed on the cluster, so the slot may advance.
func (r *Receiver) Ack(ctx context.Context, lsn pgoutput.LSN) error {
	r.mu.Lock()
	if lsn > r.flushed {
		r.flushed = lsn
	}
	r.mu.Unlock()
	return r.status(false)
}

func (r *Receiver) status(reply bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	written := r.received
	if r.flushed > written {
		written = r.flushed
	}
	su := pgoutput.StatusUpdate{Written: written, Flushed: r.flushed, Applied: r.flushed, Time: time.Now(), ReplyRequested: reply}
	buf, err := (&pgproto3.CopyData{Data: su.Encode()}).Encode(nil)
	if err != nil {
		return err
	}
	return r.conn.Frontend().SendUnbufferedEncodedCopyData(buf)
}

// Close ends the connection (the slot stays: the keeper drops it at the end of the transfer).
// The close is bounded: a source that does not answer must not hold the caller for ever.
func (r *Receiver) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	return r.conn.Close(ctx)
}

const closeTimeout = 10 * time.Second
