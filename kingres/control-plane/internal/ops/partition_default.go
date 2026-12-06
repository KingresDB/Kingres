// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The default partition of a table with a policy (issue 58, ADR 0069). kingres_timepart (the version that follows 0.4; its number is a placeholder until the
// merge) accepts a policy for a table that has a DEFAULT partition and decides when a range is created whether the default allows it: it is clear (empty,
// or holds rows and is no larger than kingres_timepart.default_scan_max_mb with none in the range) or it blocks the range (it holds a row of the range, or
// rows and is larger than the setting). The control plane only shows that state; the refusal is the extension's, in the run history. Before the extension is
// updated in a database the state is "unknown" for a table that has a default (the extension of 0.4 refuses such a policy, so only a default that was made
// after the policy can be there).

// sqlDefaultAvailable tells whether the extension has the functions that read the state of the default partition.
func sqlDefaultAvailable(ctx context.Context, q querier) bool {
	var ok bool
	if err := q.QueryRow(ctx, `SELECT pg_catalog.to_regprocedure('kingres.timepart__default_state(oid,text,text,boolean)') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

// defaultStateName turns a state of the extension into the name of the contract.
func defaultStateName(s string) string {
	switch s {
	case "has_rows":
		return "hasRows"
	case "not_empty":
		return "notEmpty"
	case "empty", "clear", "none":
		return s
	}
	return "unknown"
}

// defaultWorse orders the states by how much they hold a range back: a state that blocks beats one that does not, and a state that is not known beats a clear one.
func defaultWorse(a, b string) bool {
	rank := map[string]int{"none": 0, "empty": 1, "clear": 2, "unknown": 3, "notEmpty": 4, "hasRows": 5}
	return rank[a] > rank[b]
}

// defaultDetail is the sentence that says what the default holds; the key is the smallest one found in the range, which the extension gives only to a caller
// that may read the default (the service role is a superuser, so it does).
func defaultDetail(name, state string, bytes *int64, key *string, note *string) *string {
	var d string
	switch state {
	case "empty":
		d = fmt.Sprintf("The default partition %s is empty.", name)
	case "clear":
		d = fmt.Sprintf("The default partition %s holds rows, none in the range, and is no larger than kingres_timepart.default_scan_max_mb.", name)
	case "hasRows":
		d = fmt.Sprintf("The default partition %s holds a row of the range", name)
		if key != nil {
			d += " (the smallest key found is " + *key + ")"
		}
		d += ": the range and the ranges after it are not created until the rows are moved."
	case "notEmpty":
		if note != nil && *note == "foreign" {
			d = fmt.Sprintf("The default partition %s is a foreign table, which cannot be read, so no range is created beside it.", name)
		} else {
			d = fmt.Sprintf("The default partition %s holds rows and is larger than kingres_timepart.default_scan_max_mb allows", name)
			if bytes != nil {
				d += fmt.Sprintf(" (%d bytes)", *bytes)
			}
			d += ": no range is created beside it until it is emptied or the setting is raised."
		}
	default:
		d = fmt.Sprintf("The state of the default partition %s is not known (the extension has to be updated, or the table is distributed).", name)
	}
	return &d
}

// defaultStateOf reads the state of the default partition of a table for the range [from, to): nil for a table that has none.
func defaultStateOf(ctx context.Context, q querier, schema, table string, from, to time.Time) (*api.PartitionDefaultState, error) {
	var name *string
	var state *string
	var bytes *int64
	var key, note *string
	err := q.QueryRow(ctx, `SELECT k.r_default::text, s.o_state, s.o_bytes, s.o_key, s.o_note
		FROM kingres.timepart__key_info($1::regclass::oid) k,
		LATERAL kingres.timepart__default_state($1::regclass::oid, kingres.timepart__bound_literal(k.r_keytype, $2::timestamptz),
			kingres.timepart__bound_literal(k.r_keytype, $3::timestamptz), false) s`, qualified(schema, table), from, to).Scan(&name, &state, &bytes, &key, &note)
	if err != nil {
		return nil, err
	}
	if name == nil || state == nil || *state == "none" {
		return nil, nil
	}
	st := defaultStateName(*state)
	return &api.PartitionDefaultState{Name: *name, State: st, Detail: defaultDetail(*name, st, bytes, key, note)}, nil
}

// tableDefaultName returns the name of the default partition of a table, nil when it has none.
func tableDefaultName(ctx context.Context, q querier, schema, table string) (*string, error) {
	var name *string
	if err := q.QueryRow(ctx, `SELECT k.r_default::text FROM kingres.timepart__key_info($1::regclass::oid) k`, qualified(schema, table)).Scan(&name); err != nil {
		return nil, err
	}
	return name, nil
}

// policyDefaultState is the state of the default partition for the policy of a table: the worst state over the ranges the plan would create now, or, when
// there is nothing to create, the state for an empty range (empty, clear or not empty). Nil when the table has no default partition.
func policyDefaultState(ctx context.Context, q querier, schema, table string) (*api.PartitionDefaultState, error) {
	name, err := tableDefaultName(ctx, q, schema, table)
	if err != nil || name == nil {
		return nil, err
	}
	if !sqlDefaultAvailable(ctx, q) {
		return &api.PartitionDefaultState{Name: *name, State: "unknown", Detail: defaultDetail(*name, "unknown", nil, nil, nil)}, nil
	}
	rows, err := q.Query(ctx, `SELECT c.state, c.range_from, c.range_to FROM kingres.timepart_default_check($1::regclass, now()) c`, qualified(schema, table))
	if err != nil {
		return nil, err
	}
	worst := ""
	var wfrom, wto time.Time
	for rows.Next() {
		var s string
		var f, t time.Time
		if err := rows.Scan(&s, &f, &t); err != nil {
			rows.Close()
			return nil, err
		}
		if st := defaultStateName(s); worst == "" || defaultWorse(st, worst) {
			worst, wfrom, wto = st, f, t
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if worst == "" {
		// nothing to create now: the state of the default for an empty range says whether it is empty, clear or too large
		now := time.Now().UTC()
		return defaultStateOf(ctx, q, schema, table, now, now)
	}
	return defaultStateOf(ctx, q, schema, table, wfrom, wto)
}

// ucFirst makes the first letter of a sentence a capital.
func ucFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
