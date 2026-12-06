// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// Holes in the partitions ahead (issue 55).
//
// kingres_timepart creates the cells of the grid of the policy that no existing partition touches. A partition made by hand whose bounds are not on the grid
// (for instance UTC month bounds under a policy in Asia/Tehran) overlaps a cell without covering it, so the cell is left out and the cells after it are still
// created: the table ends up with a range that no partition holds, and an INSERT into it fails. The plan, a put of the policy and the create phase of a run
// refuse such a policy here, before anything is created, and name the range and the partitions off the grid. The health of a policy counts the partitions
// ahead only up to the first hole.

// span is a half-open range [Lo, Hi) of partition bounds, in the bound space of the partitions (for a timestamp or date key, wall clock values read as UTC).
type span struct{ Lo, Hi time.Time }

// querier is what a transaction and a connection both are.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// firstGap returns the first range that no span holds, that ends after "after" (a range that a write at or after that time can fall into) and that starts before
// "before" (the horizon of the partitions that a run creates ahead: what lies beyond it is the work of later runs). Ranges that end at
// or before it (history that retention removed, cells that are too old to create) are not a problem of the partitions ahead.
func firstGap(spans []span, after, before time.Time) (span, bool) {
	// A range before the first span is not a hole of the partitions: the plan always creates the cell of "now", and the cells from the first partition on, so
	// nothing is missing there that the policy would leave out; only the ranges between spans are looked at.
	s := append([]span(nil), spans...)
	sort.Slice(s, func(i, j int) bool { return s[i].Lo.Before(s[j].Lo) })
	var top time.Time
	for i, p := range s {
		if i > 0 && p.Lo.After(top) && p.Lo.After(after) && top.Before(before) {
			return span{Lo: top, Hi: p.Lo}, true
		}
		if i == 0 || p.Hi.After(top) {
			top = p.Hi
		}
	}
	return span{}, false
}

// coveredUntil returns the end of the unbroken run of spans that holds the instant at, and false when no span holds it.
func coveredUntil(spans []span, at time.Time) (time.Time, bool) {
	s := append([]span(nil), spans...)
	sort.Slice(s, func(i, j int) bool { return s[i].Lo.Before(s[j].Lo) })
	var end time.Time
	covered := false
	for _, p := range s {
		if covered {
			if p.Lo.After(end) {
				break
			}
			if p.Hi.After(end) {
				end = p.Hi
			}
			continue
		}
		if !p.Lo.After(at) && p.Hi.After(at) {
			covered, end = true, p.Hi
		}
	}
	return end, covered
}

// existingSpans reads the bounds of the partitions of a table, the default partition left out; an unbounded side is read as the earliest or the latest
// time that a timestamp holds in practice.
func existingSpans(ctx context.Context, q querier, schema, table string) ([]span, error) {
	rows, err := q.Query(ctx, `SELECT greatest(c.lo, '0100-01-01 00:00:00+00'::timestamptz), least(c.hi, '9999-01-01 00:00:00+00'::timestamptz)
		FROM kingres.timepart__children($1::regclass::oid) c WHERE NOT c.is_default`, qualified(schema, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []span
	for rows.Next() {
		var s span
		if err := rows.Scan(&s.Lo, &s.Hi); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// effectiveTime is the instant on the grid of the table that stands for t: t itself for a timestamptz key, the wall clock of the zone read as UTC for a
// timestamp or date key (kingres_timepart does the same for the bounds).
func effectiveTime(ctx context.Context, q querier, schema, table, tz string, t time.Time) (time.Time, error) {
	var e time.Time
	err := q.QueryRow(ctx, `SELECT kingres.timepart__eff($1::timestamptz, k.r_keytype, $2::text) FROM kingres.timepart__key_info($3::regclass::oid) k`,
		t, tz, qualified(schema, table)).Scan(&e)
	return e, err
}

// checkNoGap refuses (partition_policy_conflict) a policy whose creations, together with the partitions the table has, leave a range ahead of asOf with no
// partition. creates are the ranges of the actions of kind create of its plan.
func checkNoGap(ctx context.Context, q querier, schema, table, every, ahead, tz string, asOf time.Time, creates []span) error {
	have, err := existingSpans(ctx, q, schema, table)
	if err != nil {
		return err
	}
	eff, horizon, err := horizonOf(ctx, q, schema, table, tz, ahead, asOf)
	if err != nil {
		return err
	}
	g, ok := firstGap(append(have, creates...), eff, horizon)
	if !ok {
		return nil
	}
	var names []string
	rows, err := q.Query(ctx, `SELECT m.part_name::text FROM kingres.timepart__key_info($1::regclass::oid) k,
		kingres.timepart__misaligned($1::regclass::oid, $2::interval, CASE WHEN k.r_keytype = 'timestamptz' THEN $3::text ELSE 'UTC' END) m ORDER BY m.lo`,
		qualified(schema, table), every, tz)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return gapProblem(schema, table, tz, g, names)
}

func gapProblem(schema, table, tz string, g span, off []string) error {
	msg := fmt.Sprintf("The policy would leave table %s.%s with no partition for %s to %s, so an insert of a row in that range would fail (or, with a default partition, land in it).",
		schema, table, g.Lo.UTC().Format(time.RFC3339), g.Hi.UTC().Format(time.RFC3339))
	if len(off) > 0 {
		msg += " The bounds of these partitions are not on the grid of the policy (time zone " + tz + "): " + strings.Join(off, ", ") + "."
	}
	msg += " Use a time zone and an interval whose grid matches the existing bounds (for example UTC when they were made in UTC), or make the partition for the range by hand."
	return problem.New(problem.PartitionPolicyConflict, msg)
}

// createSpans reads the ranges of the actions of kind create of the plan of the stored policy at asOf.
func createSpans(ctx context.Context, q querier, schema, table string, asOf time.Time) ([]span, error) {
	rows, err := q.Query(ctx, `SELECT range_from, range_to FROM kingres.timepart_plan($1::regclass, $2) WHERE kind = 'create'`, qualified(schema, table), asOf)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []span
	for rows.Next() {
		var s span
		if err := rows.Scan(&s.Lo, &s.Hi); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// checkStoredPolicyNoGap is checkNoGap for the stored policy of the table at asOf.
func checkStoredPolicyNoGap(ctx context.Context, q querier, schema, table string, asOf time.Time) error {
	if sqlGapAvailable(ctx, q) {
		return checkStoredPolicyNoGapSQL(ctx, q, schema, table, asOf)
	}
	var every, ahead, tz string
	if err := q.QueryRow(ctx, `SELECT p.partition_every::text, p.create_ahead::text, p.timezone FROM kingres.timepart_policy p WHERE p.schema_name = $1 AND p.table_name = $2`,
		schema, table).Scan(&every, &ahead, &tz); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// The policy was removed between the start of the run and now (the put and the delete are refused while a run goes, so this is a narrow race):
			// nothing to check, and the run refuses a table without a policy itself.
			return nil
		}
		return err
	}
	cs, err := createSpans(ctx, q, schema, table, asOf)
	if err != nil {
		return err
	}
	return checkNoGap(ctx, q, schema, table, every, ahead, tz, asOf, cs)
}

// partitionsAhead is the time from now to the end of the unbroken run of partitions that holds now, as an ISO 8601 interval: PT0S when no partition holds
// now. A hole stops the count.
func partitionsAhead(ctx context.Context, q querier, schema, table, tz string) (string, error) {
	have, err := existingSpans(ctx, q, schema, table)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	eff, err := effectiveTime(ctx, q, schema, table, tz, now)
	if err != nil {
		return "", err
	}
	end, ok := coveredUntil(have, eff)
	if sqlGapAvailable(ctx, q) {
		// the rule in SQL (kingres_timepart 0.5 and later): the same answer, asked of the extension so that the two cannot drift
		var e *time.Time
		if err := q.QueryRow(ctx, `SELECT kingres.timepart__covered_until($1::regclass::oid, $2::timestamptz)`, qualified(schema, table), eff).Scan(&e); err != nil {
			return "", err
		}
		end, ok = time.Time{}, e != nil
		if e != nil {
			end = *e
		}
	}
	if !ok {
		return "PT0S", nil
	}
	// An unbounded upper bound (MAXVALUE) is read as the year 9999: show a hundred years at most.
	if limit := eff.AddDate(100, 0, 0); end.After(limit) {
		end = limit
	}
	var s string
	err = q.QueryRow(ctx, `SELECT greatest($1::timestamptz - $2::timestamptz, interval '0')::text`, end, eff).Scan(&s)
	return s, err
}

// horizonOf returns the instant on the grid that stands for asOf and the instant that is createAhead later on the grid of the policy: the cells that start
// before it are the ones that a run creates.
func horizonOf(ctx context.Context, q querier, schema, table, tz, ahead string, asOf time.Time) (eff, horizon time.Time, err error) {
	err = q.QueryRow(ctx, `SELECT e.v, kingres.timepart__add(e.v, $3::interval, CASE WHEN k.r_keytype = 'timestamptz' THEN $2::text ELSE 'UTC' END, 1)
		FROM kingres.timepart__key_info($4::regclass::oid) k, LATERAL (SELECT kingres.timepart__eff($1::timestamptz, k.r_keytype, $2::text) AS v) e`,
		asOf, tz, ahead, qualified(schema, table)).Scan(&eff, &horizon)
	return
}

// sqlGapAvailable tells whether the extension in the database has the rule of the gaps in SQL (kingres_timepart 0.5 and later; the number is a placeholder
// until the merge). It is then asked, so that the control plane and the extension cannot give two answers; for an older extension the Go rule of this file is
// the answer. The test corpus of both is one file (contrib/kingres_timepart/t/gap_corpus.json).
func sqlGapAvailable(ctx context.Context, q querier) bool {
	var ok bool
	if err := q.QueryRow(ctx, `SELECT pg_catalog.to_regprocedure('kingres.timepart__grid_conflict(oid,interval,text,interval,interval,text,interval,timestamptz)') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

// checkStoredPolicyNoGapSQL is checkStoredPolicyNoGap with the rule asked of the extension.
func checkStoredPolicyNoGapSQL(ctx context.Context, q querier, schema, table string, asOf time.Time) error {
	var every, ahead, tz, action string
	var retention, columnar *string
	if err := q.QueryRow(ctx, `SELECT p.partition_every::text, p.create_ahead::text, p.timezone, p.retention::text, p.retention_action, p.columnar_after::text
		FROM kingres.timepart_policy p WHERE p.schema_name = $1 AND p.table_name = $2`, schema, table).Scan(&every, &ahead, &tz, &retention, &action, &columnar); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // see checkStoredPolicyNoGap
		}
		return err
	}
	var msg *string
	err := q.QueryRow(ctx, `SELECT g.message FROM kingres.timepart__grid_conflict($1::regclass::oid, $2::interval, $3, $4::interval, $5::interval, $6, $7::interval, $8) g`,
		qualified(schema, table), every, tz, ahead, retention, action, columnar, asOf).Scan(&msg)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return problem.New(problem.PartitionPolicyConflict, ucFirst(*msg))
}
