// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The emptying of a private clone for a structure-only clone (design 11.3). The clone is a full copy that is made new and then emptied here, on every group, before it is
// opened: one TRUNCATE of every user table with routing off, so that it clears this node only and the sharding extension does nothing. The catalog of the extension, the
// definitions and everything else a template carries stay.

// userTablesSQL names the tables that the TRUNCATE takes: the ordinary and partitioned tables that are not partitions (a partitioned parent empties its partitions) and are
// not members of an extension (the catalog of the sharding extension and the run history of the others are left), in schemas that are not the system's. The leftover
// copies of moves are dropped before. Foreign tables are refused apart.
const userTablesSQL = `SELECT pg_catalog.quote_ident(n.nspname) || '.' || pg_catalog.quote_ident(c.relname)
	FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
	WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition AND c.relpersistence <> 't'
	  AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'
	  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid = c.oid AND d.deptype = 'e')
	  AND NOT (n.nspname = 'kingres' AND c.relname ~ '^(orphan_s?[0-9]+_[0-9]+|kingres_old_[0-9]+)')
	ORDER BY n.nspname, c.relname`

// emptyRefusals reads the tables that keep a structure-only clone from being made: a foreign table, and a user table with an enabled TRUNCATE trigger (the code of the owner of
// the table, which would run as the service role).
func emptyRefusals(ctx context.Context, d *pgx.Conn) ([]clonesnap.EmptyRefusal, error) {
	rows, err := d.Query(ctx, `SELECT 'truncate_trigger_present', pg_catalog.quote_ident(n.nspname) || '.' || pg_catalog.quote_ident(c.relname)
		FROM pg_catalog.pg_trigger t JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE NOT t.tgisinternal AND t.tgenabled <> 'D' AND (t.tgtype & 32) <> 0 AND c.relkind IN ('r', 'p')
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		UNION ALL
		SELECT 'foreign_table', pg_catalog.quote_ident(n.nspname) || '.' || pg_catalog.quote_ident(c.relname)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind = 'f' AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []clonesnap.EmptyRefusal
	for rows.Next() {
		var r clonesnap.EmptyRefusal
		if err := rows.Scan(&r.Code, &r.Table); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// stepEmpty is StepEmpty on one group. The call names the private clone in Database, and Params.Private must be the same name: it must be a clone's private name and the
// database must carry its marker and be owned by the service role. Everything is idempotent: emptied again, it finds nothing to do.
func (o *Ops) stepEmpty(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	priv := req.Params.Private
	if err := privateCopyName(priv); err != nil || !strings.HasPrefix(priv, importdb.ClonePrefix) || req.Database != priv {
		return clonesnap.StepResult{}, fmt.Errorf("%w: this is not the private copy of a clone", ErrCloneStep)
	}
	st, err := databaseStateOf(ctx, c, priv)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	if !st.Exists || st.Comment != importdb.Marker(priv) || !st.ServiceOwned {
		return clonesnap.StepResult{}, errors.New("the database is not the private copy of this clone")
	}
	d, err := o.cloneConn(ctx, req.Instance, priv)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	defer func() { _ = d.Close(context.WithoutCancel(ctx)) }()
	res := clonesnap.StepResult{Primary: true}
	refs, err := emptyRefusals(ctx, d)
	if err != nil {
		return res, err
	}
	res.Refusals = refs
	if req.Params.Check || len(refs) > 0 {
		return res, nil
	}
	rep := &clonesnap.EmptyReport{}
	tx, err := d.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Routing off: a TRUNCATE then clears this node's tables only and the sharding extension's hook does nothing (R16).
	if _, err := tx.Exec(ctx, `SELECT pg_catalog.set_config('kingres_shard.enable_routing', 'off', true)`); err != nil {
		return res, err
	}
	// The leftover copies of moves and operations hold real rows of the tables of users.
	old, err := stringsOf(ctx, tx, `SELECT pg_catalog.quote_ident(n.nspname) || '.' || pg_catalog.quote_ident(c.relname)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'kingres' AND c.relkind IN ('r', 'p') AND NOT c.relispartition AND c.relname ~ '^(orphan_s?[0-9]+_[0-9]+|kingres_old_[0-9]+)'
		ORDER BY c.relname`)
	if err != nil {
		return res, err
	}
	for _, t := range old {
		if _, err := tx.Exec(ctx, "DROP TABLE "+t); err != nil {
			return res, fmt.Errorf("the leftover copy %s could not be dropped: %w", t, err)
		}
		rep.Dropped++
	}
	tables, err := stringsOf(ctx, tx, userTablesSQL)
	if err != nil {
		return res, err
	}
	if len(tables) > 0 {
		if _, err := tx.Exec(ctx, "TRUNCATE "+strings.Join(tables, ", ")+" RESTART IDENTITY"); err != nil {
			return res, fmt.Errorf("the tables could not be truncated: %w", err)
		}
	}
	rep.Tables = len(tables)
	// The sequences that no column owns (a column's own are restarted by RESTART IDENTITY).
	seqs, err := stringsOf(ctx, tx, `SELECT pg_catalog.quote_ident(n.nspname) || '.' || pg_catalog.quote_ident(c.relname)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind = 'S' AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%'
		  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid = c.oid AND d.deptype IN ('a', 'i', 'e'))
		ORDER BY 1`)
	if err != nil {
		return res, err
	}
	for _, s := range seqs {
		if _, err := tx.Exec(ctx, "ALTER SEQUENCE "+s+" RESTART"); err != nil {
			return res, fmt.Errorf("the sequence %s could not be restarted: %w", s, err)
		}
		rep.Sequences++
	}
	// The large objects.
	if err := tx.QueryRow(ctx, `WITH gone AS (SELECT pg_catalog.lo_unlink(oid) FROM pg_catalog.pg_largeobject_metadata) SELECT pg_catalog.count(*)::pg_catalog.int4 FROM gone`).Scan(&rep.LargeObjects); err != nil {
		return res, fmt.Errorf("the large objects could not be removed: %w", err)
	}
	left, err := stringsOf(ctx, tx, `SELECT pg_catalog.quote_ident(n.nspname) || '.' || pg_catalog.quote_ident(c.relname)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid = c.oid AND d.deptype = 'e'
		JOIN pg_catalog.pg_extension e ON e.oid = d.refobjid
		WHERE c.relkind IN ('r', 'p') AND c.reltuples > 0 AND e.extname <> 'kingres_shard' AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		ORDER BY 1 LIMIT 20`)
	if err != nil {
		return res, err
	}
	sort.Strings(left)
	rep.Left = left
	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	res.Emptied = rep
	return res, nil
}

func stringsOf(ctx context.Context, tx pgx.Tx, sql string) ([]string, error) {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// emptyClone is the emptying of a structure-only clone on every group (11.3): the refusals are read on every group first and nothing is changed while there is one, then
// every group is emptied. The clone is private and closed, and it is removed whole when any group fails.
func (o *Ops) emptyClone(ctx context.Context, net closureNet, groups []closureGroup, priv string, say func(string)) error {
	check, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepEmpty, Database: priv, Params: clonesnap.StepParams{Private: priv, Check: true}})
	})
	if err != nil {
		return err
	}
	var trig, foreign []string
	for _, g := range groups {
		for _, r := range check[g.Group].Refusals {
			switch r.Code {
			case clonesnap.EmptyTruncateTrigger:
				trig = append(trig, r.Table)
			case clonesnap.EmptyForeignTable:
				foreign = append(foreign, r.Table)
			}
		}
	}
	if len(trig) > 0 {
		return closureErr(problem.TruncateTriggerPresent, false, "a structure-only clone empties the tables, and %s has an enabled TRUNCATE trigger, whose code would run as the service role: disable it, or clone with the data", strings.Join(uniqueSorted(trig), ", "))
	}
	if len(foreign) > 0 {
		return closureErr(problem.Unprocessable, false, "a structure-only clone cannot empty a foreign table: %s", strings.Join(uniqueSorted(foreign), ", "))
	}
	res, err := onGroups(ctx, groups, func(ctx context.Context, g closureGroup) (clonesnap.StepResult, error) {
		return net.Step(ctx, g, clonesnap.StepRequest{Kind: clonesnap.StepEmpty, Database: priv, Params: clonesnap.StepParams{Private: priv}})
	})
	if err != nil {
		return err
	}
	var tables, dropped, seqs, lobs int
	var left []string
	for _, g := range groups {
		if e := res[g.Group].Emptied; e != nil {
			tables += e.Tables
			dropped += e.Dropped
			seqs += e.Sequences
			lobs += e.LargeObjects
			left = append(left, e.Left...)
		}
	}
	text := fmt.Sprintf("N12 emptied: %d tables, %d leftover copies dropped, %d sequences restarted, %d large objects removed", tables, dropped, seqs, lobs)
	if left = uniqueSorted(left); len(left) > 0 {
		text += "; left as they are: " + strings.Join(left, ", ")
	}
	say(text)
	return nil
}

func uniqueSorted(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
