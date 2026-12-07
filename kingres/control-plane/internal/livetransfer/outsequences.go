// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The values of the sequences (design section 27.16). Logical replication does not carry them, so the run reads them on every group and sets the carried sequences of the
// target ahead of what any group gave. The target never hands out a value that the cluster gave, and a value is never lowered.

// SequenceMargin is how many increments the target is set ahead of the largest value that a group gave.
const SequenceMargin = 1000

// SequenceSyncMinutes is how often the keeper sets the values of a streaming transfer.
const SequenceSyncMinutes = 5

// SequenceStateSQL reads one sequence from pg_sequences: the last value as text (empty when the sequence was never used), the increment, the minimum and the maximum.
// Arguments: the schema and the name, unquoted. It is the same on a group and on the target.
const SequenceStateSQL = `SELECT coalesce(last_value::text, ''), increment_by::text, min_value::text, max_value::text FROM pg_catalog.pg_sequences WHERE schemaname = $1 AND sequencename = $2`

// SequenceState is one sequence as a server reports it.
type SequenceState struct {
	Name      string // schema.name, unquoted
	Found     bool
	Used      bool  // the sequence has handed out a value (last_value is not null)
	Last      int64 // pg_sequences.last_value: on a cached sequence it may be ahead of what was handed out, which is the safe side
	Increment int64
	Min, Max  int64
}

// SequenceStateOf reads the answer of SequenceStateSQL (zero rows: the sequence is not there).
func SequenceStateOf(name string, rows [][]string) (SequenceState, error) {
	st := SequenceState{Name: name}
	if len(rows) == 0 {
		return st, nil
	}
	if len(rows) != 1 || len(rows[0]) != 4 {
		return st, errors.New("livetransfer: the state of a sequence is not one row of four")
	}
	r := rows[0]
	var err error
	if st.Increment, err = strconv.ParseInt(r[1], 10, 64); err != nil {
		return st, err
	}
	if st.Min, err = strconv.ParseInt(r[2], 10, 64); err != nil {
		return st, err
	}
	if st.Max, err = strconv.ParseInt(r[3], 10, 64); err != nil {
		return st, err
	}
	if r[0] != "" {
		if st.Last, err = strconv.ParseInt(r[0], 10, 64); err != nil {
			return st, err
		}
		st.Used = true
	}
	st.Found = true
	return st, nil
}

// ahead says whether a is ahead of b in the direction of the sequence (a descending sequence counts down).
func ahead(a, b, increment int64) bool {
	if increment < 0 {
		return a < b
	}
	return a > b
}

// WantedSequenceValue is the value that the target's sequence is set to: the value that is furthest along in the direction of the increment of the ones that the groups
// gave, plus SequenceMargin increments, held inside the limits of the sequence. ok is false when no group has used the sequence (nothing to set) or the groups disagree on
// the shape of the sequence (an error is better than a guess).
func WantedSequenceValue(groups []SequenceState) (value int64, ok bool, err error) {
	var best *SequenceState
	for i := range groups {
		g := &groups[i]
		if !g.Found {
			return 0, false, fmt.Errorf("%w: the sequence %s is not on every group", ErrPlan, g.Name)
		}
		if g.Increment == 0 {
			return 0, false, fmt.Errorf("%w: the sequence %s has no increment", ErrPlan, g.Name)
		}
		if best != nil && (g.Increment != best.Increment || g.Min != best.Min || g.Max != best.Max) {
			return 0, false, fmt.Errorf("%w: the sequence %s differs between groups", ErrPlan, g.Name)
		}
		if !g.Used {
			if best == nil {
				best = g
			}
			continue
		}
		if best == nil || !best.Used || ahead(g.Last, best.Last, g.Increment) {
			best = g
		}
	}
	if best == nil || !best.Used {
		return 0, false, nil
	}
	return addMargin(best.Last, best.Increment, best.Min, best.Max), true, nil
}

// addMargin is last + SequenceMargin*increment, held inside min and max without overflow.
func addMargin(last, inc, min, max int64) int64 {
	step := inc
	if step > 0 && step > math.MaxInt64/SequenceMargin {
		return max
	}
	if step < 0 && step < math.MinInt64/SequenceMargin {
		return min
	}
	step *= SequenceMargin
	switch {
	case step > 0 && last > math.MaxInt64-step:
		return max
	case step < 0 && last < math.MinInt64-step:
		return min
	}
	v := last + step
	if v > max {
		return max
	}
	if v < min {
		return min
	}
	return v
}

// TableSequencesSQL finds, on the target, the sequences that the given tables (quoted schema-qualified names, as text[]) use: the ones that a column owns (a serial column,
// an identity column) and the ones that a default calls nextval on. The values are set for exactly these, whatever the structure said, so an identity column and a table that
// was adopted are covered.
const TableSequencesSQL = `SELECT DISTINCT n.nspname || '.' || c.relname
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind = 'S' AND c.oid IN (
	SELECT d.objid FROM pg_catalog.pg_depend d
	WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.refclassid = 'pg_catalog.pg_class'::regclass AND d.deptype IN ('a', 'i')
	  AND d.refobjid IN (SELECT pg_catalog.to_regclass(t) FROM pg_catalog.unnest($1::text[]) t)
	UNION
	SELECT d.refobjid FROM pg_catalog.pg_attrdef ad
	JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_attrdef'::regclass AND d.objid = ad.oid AND d.refclassid = 'pg_catalog.pg_class'::regclass
	WHERE ad.adrelid IN (SELECT pg_catalog.to_regclass(t) FROM pg_catalog.unnest($1::text[]) t))
ORDER BY 1`

// none says whether no group has the sequence.
func none(groups []SequenceState) bool {
	for _, g := range groups {
		if g.Found {
			return false
		}
	}
	return true
}

// SetSequence is the statement that sets a sequence of the target: the next value after the given one is the one after it (is_called true).
func SetSequence(name string, value int64) (Stmt, error) {
	schema, n := splitTable(name)
	q, err := sqlx.QualifiedIdent(schema, n)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "SELECT pg_catalog.setval($1::regclass, $2, true)", Args: []any{q.String(), value}}, nil
}

// SyncSequences sets the carried sequences of the target ahead of what every group gave. It reads every group first and sets nothing when any group does not answer (a
// value from part of the groups could be behind). A sequence that the target already has further along is left alone. It returns how many sequences it set.
func (r *OutRun) SyncSequences(ctx context.Context) (int, error) {
	quoted := make([]string, 0, len(r.Tables))
	for _, t := range r.Tables {
		q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
		if err != nil {
			return 0, err
		}
		quoted = append(quoted, q.String())
	}
	names, err := r.Target.TableSequences(ctx, quoted)
	if err != nil {
		return 0, err
	}
	if len(names) == 0 {
		return 0, nil
	}
	perGroup := map[string][]SequenceState{}
	for _, g := range r.Groups {
		sts, err := r.Source.Sequences(ctx, g.Group, names)
		if err != nil {
			return 0, err
		}
		if len(sts) != len(names) {
			return 0, errors.New("livetransfer: a group did not report every sequence")
		}
		for _, s := range sts {
			perGroup[s.Name] = append(perGroup[s.Name], s)
		}
	}
	want := map[string]int64{}
	for _, n := range names {
		if none(perGroup[n]) {
			continue // a sequence of the target that the cluster does not have is not ours to set
		}
		v, ok, err := WantedSequenceValue(perGroup[n])
		if err != nil {
			return 0, err
		}
		if ok {
			want[n] = v
		}
	}
	if len(want) == 0 {
		return 0, nil
	}
	have, err := r.Target.Sequences(ctx, names)
	if err != nil {
		return 0, err
	}
	cur := map[string]SequenceState{}
	for _, s := range have {
		cur[s.Name] = s
	}
	set := 0
	for _, n := range names {
		v, ok := want[n]
		if !ok {
			continue
		}
		t, found := cur[n]
		if !found || !t.Found {
			return set, fmt.Errorf("%w: the sequence %s is not on the target", ErrPlan, n)
		}
		if t.Used && !ahead(v, t.Last, t.Increment) {
			continue // the target is there already, a value is never lowered
		}
		st, err := SetSequence(n, v)
		if err != nil {
			return set, err
		}
		if err := r.Target.Exec(ctx, st); err != nil {
			return set, err
		}
		set++
	}
	return set, nil
}
