// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package intransfer holds the parts of the incoming direction of live transfer (phase 24) that talk to servers: the facts of a target table, the receiver of the
// logical stream of a source, and the copier of a table. Everything it feeds goes through the common change-event format (internal/cce) into internal/applier.
package intransfer

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// Querier is the part of a pgx connection that the facts reader needs.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// TargetTable reads the catalog of the target (as the service role, on the coordinator) for one table of the stream: the type of every column the stream carries
// (matched by name; a stream column the target lacks is an error), the facts that decide the path, and the table of the plan with its path. The same function serves the
// preflight (which reports Choice and Reason) and the start of the stream.
func TargetTable(ctx context.Context, q Querier, st *cce.Structure, schema, name string) (*applier.Table, applier.Choice, error) {
	qual := pgx.Identifier{schema, name}.Sanitize()
	var oid uint32
	if err := q.QueryRow(ctx, "SELECT to_regclass($1)::oid", qual).Scan(&oid); err != nil || oid == 0 {
		return nil, applier.Choice{}, fmt.Errorf("intransfer: the table %s does not exist on the target", qual)
	}
	rows, err := q.Query(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod), a.attgenerated <> '', a.attidentity = 'a'
FROM pg_attribute a WHERE a.attrelid = $1 AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`, oid)
	if err != nil {
		return nil, applier.Choice{}, err
	}
	type tcol struct {
		typ         string
		gen, always bool
	}
	cols := map[string]tcol{}
	var order []string
	for rows.Next() {
		var n string
		var c tcol
		if err := rows.Scan(&n, &c.typ, &c.gen, &c.always); err != nil {
			rows.Close()
			return nil, applier.Choice{}, err
		}
		cols[n] = c
		order = append(order, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, applier.Choice{}, err
	}
	t := &applier.Table{Schema: schema, Name: name, Types: make([]string, len(st.Columns)), Structure: cloneStructure(st)}
	carried := map[string]bool{}
	for i, c := range st.Columns {
		tc, ok := cols[c.Name]
		if !ok {
			return nil, applier.Choice{}, fmt.Errorf("intransfer: the column %q of the stream is not on the target table %s", c.Name, qual)
		}
		carried[c.Name] = true
		t.Types[i] = tc.typ
		t.Structure.Columns[i].Generated = tc.gen
		t.Structure.Columns[i].IdentityAlways = tc.always
	}
	var f applier.TargetFacts
	for _, n := range order {
		if !carried[n] && !cols[n].gen {
			f.ExtraColumns = true
		}
	}
	var am string
	if err := q.QueryRow(ctx, `SELECT coalesce((SELECT amname FROM pg_am WHERE oid = c.relam), '') FROM pg_class c WHERE c.oid = $1`, oid).Scan(&am); err != nil {
		return nil, applier.Choice{}, err
	}
	f.AppendOnly = am == "columnar"
	if err := q.QueryRow(ctx, `SELECT
 EXISTS (SELECT 1 FROM pg_constraint WHERE (confrelid = $1 OR conrelid = $1) AND contype = 'f'),
 EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = $1 AND NOT tgisinternal AND tgname <> $2),
 EXISTS (SELECT 1 FROM pg_rewrite WHERE ev_class = $1 AND rulename <> '_RETURN')`, oid, applier.GuardTriggerName).Scan(&f.ReferencedByForeignKey, &f.HasUserTriggers, &f.HasRules); err != nil {
		return nil, applier.Choice{}, err
	}
	var hasLedger bool
	if err := q.QueryRow(ctx, "SELECT to_regclass('kingres.ledger_table') IS NOT NULL").Scan(&hasLedger); err != nil {
		return nil, applier.Choice{}, err
	}
	if hasLedger {
		if err := q.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM kingres.ledger_table WHERE relid = $1::oid::regclass)", oid).Scan(&f.Ledger); err != nil {
			return nil, applier.Choice{}, err
		}
	}
	// a reference table is written on every node: its insert takes typed parameters (applier.Table.Values)
	var hasShard bool
	if err := q.QueryRow(ctx, "SELECT to_regclass('kingres.dist_table') IS NOT NULL").Scan(&hasShard); err != nil {
		return nil, applier.Choice{}, err
	}
	if hasShard {
		if err := q.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM kingres.dist_table WHERE relid = $1::oid::regclass AND method = 'reference')", oid).Scan(&t.Values); err != nil {
			return nil, applier.Choice{}, err
		}
	}
	ch := applier.ChoosePath(f)
	t.Path = ch.Path
	return t, ch, nil
}

func cloneStructure(s *cce.Structure) *cce.Structure {
	c := *s
	c.Columns = append([]cce.Column(nil), s.Columns...)
	return &c
}
