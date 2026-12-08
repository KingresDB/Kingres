// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The source adapter of an outgoing push (design section 27.12, W5): the cluster's side of livetransfer.Source. Every call opens one connection to the primary of a
// group, as the service role, and closes it before it returns; an error is the group and the SQLSTATE, never the text of the server (a statement of the role
// carries a verifier).

// liveSQL is one session on a group primary: a statement, or a query whose columns come back as text (a NULL as the empty string).
type liveSQL interface {
	Exec(ctx context.Context, sql string, args ...any) error
	Rows(ctx context.Context, sql string, args ...any) ([][]string, error)
	Close(ctx context.Context)
}

type pgLiveSQL struct{ c *pgx.Conn }

func (p pgLiveSQL) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := p.c.Exec(ctx, sql, args...)
	return err
}

func (p pgLiveSQL) Rows(ctx context.Context, sql string, args ...any) ([][]string, error) {
	rows, err := p.c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		row := make([]string, len(vals))
		for i, v := range vals {
			if s, ok := v.(string); ok {
				row[i] = s
			} else if v != nil {
				row[i] = fmt.Sprint(v)
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (p pgLiveSQL) Close(ctx context.Context) { _ = p.c.Close(context.WithoutCancel(ctx)) }

// dialLiveSQL makes the dial of the adapter over the connection of the store to a group primary.
func dialLiveSQL(dial func(ctx context.Context, group int32, database string) (*pgx.Conn, error)) func(ctx context.Context, group int, database string) (liveSQL, error) {
	return func(ctx context.Context, group int, database string) (liveSQL, error) {
		c, err := dial(ctx, int32(group), database)
		if err != nil {
			return nil, err
		}
		return pgLiveSQL{c}, nil
	}
}

// liveSourceError keeps the group and the SQLSTATE and nothing else of an error of a group.
func liveSourceError(group int, err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return fmt.Errorf("group %d: sqlstate %s", group, pe.Code)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("group %d: %w", group, err)
	}
	return fmt.Errorf("group %d: the primary could not be reached or answered with an error", group)
}

// clusterSource implements livetransfer.Source.
type clusterSource struct {
	id       int64
	database string
	// publishing are the groups that publish something (the others have no slot and no cut); mapGroup is the group whose primary answers the counts.
	publishing []int
	mapGroup   int
	dial       func(ctx context.Context, group int, database string) (liveSQL, error)
	// oids are the recorded OIDs of the subscriptions: the tablesync slots of those are this transfer's.
	oids func(ctx context.Context) ([]uint32, error)
}

var _ livetransfer.Source = (*clusterSource)(nil)

func (s *clusterSource) with(ctx context.Context, group int, f func(q liveSQL) error) error {
	q, err := s.dial(ctx, group, s.database)
	if err != nil {
		return liveSourceError(group, err)
	}
	defer q.Close(ctx)
	if err := f(q); err != nil {
		return liveSourceError(group, err)
	}
	return nil
}

// A statement of one group is meant for that group only: the router is switched off for the session, or a GRANT on a distributed table would be sent to the
// other nodes, where the role of this group does not exist.
const liveRoutingOff = "SET kingres_shard.enable_routing = off"

// Exec implements livetransfer.Source.
func (s *clusterSource) Exec(ctx context.Context, group int, st livetransfer.Stmt) error {
	return s.with(ctx, group, func(q liveSQL) error {
		if err := q.Exec(ctx, liveRoutingOff); err != nil {
			return err
		}
		return q.Exec(ctx, st.SQL, st.Args...)
	})
}

// ListSlots implements livetransfer.Source: the main slot and the slots of the form of a tablesync slot (the caller decides which are this transfer's).
func (s *clusterSource) ListSlots(ctx context.Context, group int) ([]string, error) {
	main, err := livetransfer.SlotName(s.id, group)
	if err != nil {
		return nil, err
	}
	var out []string
	err = s.with(ctx, group, func(q liveSQL) error {
		rows, err := q.Rows(ctx, `SELECT slot_name::text FROM pg_catalog.pg_replication_slots WHERE slot_name = $1 OR slot_name ~ '^pg_[0-9]+_sync_' ORDER BY slot_name`, main)
		for _, r := range rows {
			out = append(out, r[0])
		}
		return err
	})
	return out, err
}

// A slot whose WAL is lost holds nothing back and is of no use any more: it counts as the most there can be, so the cap stops the transfer instead of reading it as healthy.
const slotStateSQL = `SELECT slot_name::text, coalesce(confirmed_flush_lsn::text, ''),
	CASE WHEN wal_status = 'lost' THEN 4611686018427387904
	     WHEN restart_lsn IS NULL THEN 0
	     ELSE greatest(0, pg_catalog.pg_wal_lsn_diff(pg_catalog.pg_current_wal_lsn(), restart_lsn))::bigint END::text
	FROM pg_catalog.pg_replication_slots WHERE slot_name = $1 OR slot_name ~ '^pg_[0-9]+_sync_'`

// SlotStates implements livetransfer.Source: per publishing group the confirmed position of the main slot and the most WAL that the main slot or a tablesync slot of a
// recorded subscription holds back.
func (s *clusterSource) SlotStates(ctx context.Context) ([]livetransfer.SlotState, map[int]int64, error) {
	oids, err := s.oids(ctx)
	if err != nil {
		return nil, nil, err
	}
	var states []livetransfer.SlotState
	retained := map[int]int64{}
	for _, g := range s.publishing {
		main, err := livetransfer.SlotName(s.id, g)
		if err != nil {
			return nil, nil, err
		}
		st := livetransfer.SlotState{Group: g}
		err = s.with(ctx, g, func(q liveSQL) error {
			rows, err := q.Rows(ctx, slotStateSQL, main)
			if err != nil {
				return err
			}
			for _, r := range rows {
				if len(r) < 3 {
					return errors.New("a slot row is short")
				}
				n, perr := strconv.ParseInt(r[2], 10, 64)
				if perr != nil || n < 0 {
					return errors.New("a retained size is not a number")
				}
				switch {
				case r[0] == main:
					st.Present = true
					if r[1] != "" {
						lsn, lerr := livetransfer.ParseLSN(r[1])
						if lerr != nil {
							return lerr
						}
						st.Confirmed = lsn
					}
				case livetransfer.IsTablesyncSlot(r[0], oids):
				default:
					continue
				}
				if n > retained[g] {
					retained[g] = n
				}
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		states = append(states, st)
	}
	return states, retained, nil
}

// RestorePoint implements livetransfer.Source: pg_create_restore_point on the primary of every publishing group.
func (s *clusterSource) RestorePoint(ctx context.Context, name string) (map[int]livetransfer.LSN, error) {
	out := map[int]livetransfer.LSN{}
	for _, g := range s.publishing {
		err := s.with(ctx, g, func(q liveSQL) error {
			rows, err := q.Rows(ctx, `SELECT pg_catalog.pg_create_restore_point($1)::text`, name)
			if err != nil {
				return err
			}
			if len(rows) != 1 {
				return errors.New("no position")
			}
			lsn, err := livetransfer.ParseLSN(rows[0][0])
			out[g] = lsn
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Count implements livetransfer.Source: the rows of a table through the router, on the map group's primary.
func (s *clusterSource) Count(ctx context.Context, t livetransfer.Table) (int64, error) {
	q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
	if err != nil {
		return 0, err
	}
	var n int64
	err = s.with(ctx, s.mapGroup, func(c liveSQL) error {
		rows, err := c.Rows(ctx, "SELECT count(*)::text FROM "+q.String())
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			return errors.New("no count")
		}
		n, err = strconv.ParseInt(rows[0][0], 10, 64)
		return err
	})
	return n, err
}

// Sequences implements livetransfer.Source: the named sequences on the primary of one group.
func (s *clusterSource) Sequences(ctx context.Context, group int, names []string) ([]livetransfer.SequenceState, error) {
	out := make([]livetransfer.SequenceState, 0, len(names))
	err := s.with(ctx, group, func(q liveSQL) error {
		for _, n := range names {
			st, err := livetransfer.ReadSequence(ctx, n, q.Rows)
			if err != nil {
				return err
			}
			out = append(out, st)
		}
		return nil
	})
	return out, err
}

// Exists implements livetransfer.Source for a role, a publication or a slot.
func (s *clusterSource) Exists(ctx context.Context, group int, kind, name string) (bool, error) {
	var sql string
	switch kind {
	case livetransfer.KindRole:
		sql = `SELECT 1::text FROM pg_catalog.pg_roles WHERE rolname = $1`
	case livetransfer.KindPublication:
		sql = `SELECT 1::text FROM pg_catalog.pg_publication WHERE pubname = $1`
	case livetransfer.KindSlot:
		sql = `SELECT 1::text FROM pg_catalog.pg_replication_slots WHERE slot_name = $1`
	default:
		return false, fmt.Errorf("livetransfer: no such kind of object on a group: %q", kind)
	}
	var found bool
	err := s.with(ctx, group, func(q liveSQL) error {
		rows, err := q.Rows(ctx, sql, name)
		found = len(rows) > 0
		return err
	})
	return found, err
}
