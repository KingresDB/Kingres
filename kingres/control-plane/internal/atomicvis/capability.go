// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// The capability of a node. Atomic visibility is gated on the presence of the objects that it calls, never on the version of the extension (owner decision
// R-INT-1 of 2026-11-30: phase 8 takes the next free version of kingres_shard at its own merge, so no version number is known now and none may be compared).
// A node is capable when every object below exists in the database, with the shape the seams document states, and the service role may call it.
//
// The list is the contract with the extension: it is the same as section 1 and 2 of kingres/docs/design/phase8-av-seams.md (a test keeps them equal). An object that
// the extension adds later for a change of the protocol is added here, so a node that lacks it is refused until it is updated.

// requiredFunction is a function of the schema kingres that kingresd calls. Result is the exact text of pg_get_function_result for a function that returns
// rows (so the names, the order and the types of the columns are checked), and "" for one whose result is not read.
type requiredFunction struct {
	Identity string
	Result   string
}

// requiredFunctions are the eight functions of the seam, with the argument types that identify them (the form to_regprocedure takes).
var requiredFunctions = []requiredFunction{
	{"kingres.av_node_status()", "TABLE(version text, mode text, scope text, recording boolean, kill boolean, window_action text, dtx_window_ms bigint, av_slop_ms bigint, " +
		"dtx_member_retention_ms bigint, settings_hash text, group_ready boolean, ready_age_ms bigint, group_note text, cluster_ready boolean, expected_hash text, " +
		"catalog_version bigint, young boolean, clock_anomaly boolean, last_overrun_age_ms bigint, oldest_prepared_age_ms bigint, member_rows bigint, " +
		"decided_pending_age_ms bigint, incident_rows bigint)"},
	{"kingres.av_metrics()", "TABLE(name text, labels jsonb, value double precision)"},
	{"kingres.av_prepared(bigint)", "TABLE(gid text, age_ms bigint)"},
	{"kingres.av_set_mode(text,text)", ""},
	{"kingres.av_set_window_action(text)", ""},
	{"kingres.av_set_kill(boolean)", ""},
	{"kingres.av_set_ready(boolean,text)", ""},
	{"kingres.av_push_cluster(boolean,text,bigint,text)", ""},
}

// requiredRelations are the tables of the schema kingres, in every database that has a mode, that the functions read and write.
var requiredRelations = []string{"kingres.av_state", "kingres.av_cluster", "kingres.dtx_member", "kingres.dtx_incident"}

// RequiredObjects lists what a node must have, in the words the refusal uses ("function kingres.av_set_kill(boolean)", "table kingres.av_state").
func RequiredObjects() []string {
	var out []string
	for _, f := range requiredFunctions {
		out = append(out, "function "+f.Identity)
	}
	for _, r := range requiredRelations {
		out = append(out, "table "+r)
	}
	return out
}

// sqlCapability reads, in one statement, whether each required object exists, the result text of the functions, and whether the service role may execute them.
// to_regprocedure and to_regclass answer NULL for an object that does not exist (they raise no error), and nothing in the schema kingres is called.
const sqlCapability = `SELECT 'function', f, to_regprocedure(f) IS NOT NULL, COALESCE(pg_catalog.pg_get_function_result(to_regprocedure(f)), ''),
	COALESCE(pg_catalog.has_function_privilege(to_regprocedure(f), 'EXECUTE'), false)
	FROM unnest($1::text[]) AS t(f)
	UNION ALL
	SELECT 'table', r, to_regclass(r) IS NOT NULL, '', true FROM unnest($2::text[]) AS u(r)`

// capabilityArgs are the two arrays of sqlCapability.
func capabilityArgs() (funcs, rels []string) {
	for _, f := range requiredFunctions {
		funcs = append(funcs, f.Identity)
	}
	return funcs, append([]string(nil), requiredRelations...)
}

// objectRow is one row of sqlCapability.
type objectRow struct {
	Kind, Name string
	Present    bool
	Result     string
	CanExecute bool
}

// missingObjects is what a node lacks, from the rows sqlCapability returned: a required object that has no row, does not exist, has another result shape, or may not
// be executed by the service role. The answer is in the order of RequiredObjects; nil means the node is capable.
func missingObjects(rows []objectRow) []string {
	have := map[string]objectRow{}
	for _, r := range rows {
		have[r.Kind+" "+r.Name] = r
	}
	var out []string
	for _, f := range requiredFunctions {
		label := "function " + f.Identity
		r, ok := have[label]
		switch {
		case !ok || !r.Present:
			out = append(out, label)
		case f.Result != "" && r.Result != f.Result:
			out = append(out, label+" (its columns are not the ones of the seams document)")
		case !r.CanExecute:
			out = append(out, label+" (the service role may not execute it)")
		}
	}
	for _, name := range requiredRelations {
		if r, ok := have["table "+name]; !ok || !r.Present {
			out = append(out, "table "+name)
		}
	}
	return out
}

// ErrUnsupported is the error of a call to a node that lacks objects of atomic visibility (errors.Is matches the MissingObjectsError that carries the list).
var ErrUnsupported = errors.New("the node lacks objects that atomic visibility needs")

// MissingObjectsError is the error of a call that was not made because the node lacks objects.
type MissingObjectsError struct {
	Node    Node
	Missing []string
}

func (e *MissingObjectsError) Error() string {
	return fmt.Sprintf("%s lacks what atomic visibility needs: %s", e.Node, SummariseMissing(e.Missing))
}

// Is makes errors.Is(err, ErrUnsupported) true.
func (e *MissingObjectsError) Is(target error) bool { return target == ErrUnsupported }

// SummariseMissing names the first objects of a list and counts the rest, so that a reason stays short.
func SummariseMissing(missing []string) string {
	const shown = 3
	if len(missing) <= shown {
		return strings.Join(missing, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(missing[:shown], ", "), len(missing)-shown)
}

// extensionAbsent is what Status reports for a database that has no kingres_shard at all: nothing in the schema is looked at, and every object is missing.
const extensionAbsent = "the extension kingres_shard is not installed in the database"

// capability asks the node, on an open connection whose schema extguard has accepted, which required objects it lacks.
func capability(ctx context.Context, c Conn) ([]string, error) {
	funcs, rels := capabilityArgs()
	rows, err := c.Query(ctx, sqlCapability, funcs, rels)
	if err != nil {
		return nil, fmt.Errorf("reading the objects of atomic visibility: %w", err)
	}
	defer rows.Close()
	var got []objectRow
	for rows.Next() {
		var r objectRow
		if err := rows.Scan(&r.Kind, &r.Name, &r.Present, &r.Result, &r.CanExecute); err != nil {
			return nil, err
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return missingObjects(got), nil
}
