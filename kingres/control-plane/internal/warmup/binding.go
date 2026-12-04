// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The binding of a policy to the table it was made for (design section 5, "How a policy recognises the table it was made for"): the keeper reads the
// identity of the table on the anchor at every pass and sets tableMissing or tableChanged; an administrator leaves tableChanged by adopting the table or
// deleting the policy; the operations of the console that change the oid on purpose re-bind in the same operation (Rebind).

type boundPolicy struct {
	ID                  int64
	Database            string
	Schema, Table       string
	Opts                PolicyOptions
	DatabaseOID, Table_ uint32
	Binding             string
}

func (c *Core) policiesOf(ctx context.Context, databases []string) ([]boundPolicy, error) {
	var out []boundPolicy
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, database_name, schema_name, table_name, warm_indexes, warm_toast, newest_partitions, bound_database_oid::bigint, bound_table_oid::bigint, binding
			FROM kingres_cp.warm_policy WHERE ($1::text[] IS NULL OR database_name = ANY ($1::text[])) ORDER BY id`, databases)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p boundPolicy
			var dbo, to int64
			if err := rows.Scan(&p.ID, &p.Database, &p.Schema, &p.Table, &p.Opts.Indexes, &p.Opts.Toast, &p.Opts.NewestPartitions, &dbo, &to, &p.Binding); err != nil {
				return err
			}
			p.DatabaseOID, p.Table_ = uint32(dbo), uint32(to)
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

func refsOf(ps []boundPolicy) []wire.WarmDatabaseRef {
	var out []wire.WarmDatabaseRef
	idx := map[string]int{}
	for _, p := range ps {
		i, ok := idx[p.Database]
		if !ok {
			i = len(out)
			idx[p.Database] = i
			out = append(out, wire.WarmDatabaseRef{Name: p.Database})
		}
		n := 0
		if p.Opts.NewestPartitions != nil {
			n = *p.Opts.NewestPartitions
		}
		out[i].Policies = append(out[i].Policies, wire.WarmPolicyRef{PolicyID: p.ID, Schema: p.Schema, Table: p.Table, Options: wire.WarmOptions{Indexes: p.Opts.Indexes, Toast: p.Opts.Toast, NewestPartitions: n}})
	}
	return out
}

// anchorStates returns the answers of the anchor instance by policy id.
func anchorStates(servers []ServerInspect) (map[int64]wire.WarmPolicyState, bool) {
	_, ai, ok := anchorOf(servers)
	if !ok {
		return nil, false
	}
	m := map[int64]wire.WarmPolicyState{}
	for _, p := range ai.Policies {
		m[p.PolicyID] = p
	}
	return m, true
}

// CheckBindings is the check of the keeper: for every policy of a database that is switched on, the identity of the table on the anchor is compared with
// the one the policy was made for. No row is tableMissing (nothing is warmed, the policy stays); another oid, of the table or of the database, is
// tableChanged (nothing is warmed on any instance, whatever the signature says, and there is no automatic adoption); the same oid is ok. An anchor that
// cannot be read, or an answer that is an error of the extension (not a missing table), changes nothing. It returns the number of policies whose binding
// changed.
func (c *Core) CheckBindings(ctx context.Context, insp Inspector) (int, error) {
	dbs, err := c.databasesOn(ctx)
	if err != nil || len(dbs) == 0 {
		return 0, err
	}
	ps, err := c.policiesOf(ctx, dbs)
	if err != nil || len(ps) == 0 {
		return 0, err
	}
	servers, err := insp.Inspect(ctx, wire.WarmInspectRequest{Databases: refsOf(ps), MaxRelations: 0})
	if err != nil {
		return 0, err
	}
	states, ok := anchorStates(servers)
	if !ok {
		return 0, nil
	}
	changed := 0
	err = c.Run(ctx, func(tx pgx.Tx) error {
		for _, p := range ps {
			st, has := states[p.ID]
			if !has {
				continue
			}
			next := p.Binding
			switch {
			case st.State == "absent":
				next = "tableMissing"
			case st.State == "ok" || (st.State == "failed" && st.RootOID != 0):
				if st.RootOID == p.Table_ && st.DatabaseOID == p.DatabaseOID {
					next = "ok"
				} else {
					next = "tableChanged"
				}
			default:
				// failed for another reason (a missing extension, a table that cannot be warmed): the identity was not read
				_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_policy SET binding_checked_at = now() WHERE id = $1`, p.ID)
				if err != nil {
					return err
				}
				continue
			}
			if next != p.Binding {
				changed++
			}
			if _, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_policy SET binding = $2, binding_checked_at = now() WHERE id = $1`, p.ID, next); err != nil {
				return err
			}
		}
		return nil
	})
	return changed, err
}

func (c *Core) databasesOn(ctx context.Context) ([]string, error) {
	var out []string
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT database_name FROM kingres_cp.warm_database WHERE enabled ORDER BY database_name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			out = append(out, n)
		}
		return rows.Err()
	})
	return out, err
}

// Rebind is called at the end of an operation of the console that changes the oid of a table on purpose (table.alter, table.distribute,
// table.undistribute, table.setStorage): the policy follows the table in the same operation (bound_by system). It is best effort: its error is for the
// log and never fails the task it is in, and with the feature off it reads the setting and returns. A table that is not on the anchor is left to the
// keeper (tableMissing).
func (c *Core) Rebind(ctx context.Context, insp Inspector, db, schema, table string) error {
	s, err := c.Reader.Read(ctx)
	if err != nil || !s.Enabled {
		return err
	}
	ps, err := c.policiesOf(ctx, []string{db})
	if err != nil {
		return err
	}
	var mine []boundPolicy
	for _, p := range ps {
		if p.Schema == schema && p.Table == table {
			mine = append(mine, p)
		}
	}
	if len(mine) == 0 {
		return nil
	}
	servers, err := insp.Inspect(ctx, wire.WarmInspectRequest{Databases: refsOf(mine)})
	if err != nil {
		return err
	}
	states, ok := anchorStates(servers)
	if !ok {
		return nil
	}
	return c.Run(ctx, func(tx pgx.Tx) error {
		for _, p := range mine {
			st := states[p.ID]
			if st.RootOID == 0 || (st.State != "ok" && st.State != "failed") {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_policy SET bound_database_oid = $2::pg_catalog.int8::pg_catalog.oid, bound_table_oid = $3::pg_catalog.int8::pg_catalog.oid,
					bound_signature = $4, bound_relkind = $5, bound_at = now(), bound_by = 'system', binding = 'ok', binding_checked_at = now(), revision = revision + 1, updated_at = now(), updated_by = 'system'
				WHERE id = $1`, p.ID, int64(st.DatabaseOID), int64(st.RootOID), st.RootSignature, relkindOf(st)); err != nil {
				return err
			}
		}
		return nil
	})
}

// DropDatabase removes the policies and the switch row of a database that the console dropped (the last step of database.drop; best effort).
func (c *Core) DropDatabase(ctx context.Context, db string) error {
	return c.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.warm_policy WHERE database_name = $1`, db); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.warm_database WHERE database_name = $1`, db)
		return err
	})
}
