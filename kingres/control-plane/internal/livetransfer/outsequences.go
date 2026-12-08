// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The values of the sequences (design section 27.16). Logical replication does not carry them, so the run reads them on every group and sets the carried sequences of the
// target ahead of what any group gave. The target never hands out a value that the cluster gave, and a value is never lowered.

// SequenceMargin is how many increments the target is set ahead of the largest value that a group gave.
const SequenceMargin = 1000

// SequenceSyncMinutes is how often the keeper sets the values of a streaming transfer.
const SequenceSyncMinutes = 5

// splitSequenceName splits the name of a sequence as the target reports it: schema.name where a part that needs it is quoted the way quote_ident does (a dot, a quote, a capital
// or a space in it), the quotes doubled inside. A part is cut at the first dot outside quotes. A name that is not well formed this way is cut at the first dot as before
// (fourth review G8).
func splitSequenceName(s string) (schema, name string) {
	part := func(i int) (string, int, bool) {
		if i >= len(s) || s[i] != '"' {
			j := strings.IndexByte(s[i:], '.')
			if j < 0 {
				return s[i:], len(s), true
			}
			return s[i : i+j], i + j, true
		}
		var b strings.Builder
		for k := i + 1; k < len(s); k++ {
			if s[k] != '"' {
				b.WriteByte(s[k])
				continue
			}
			if k+1 < len(s) && s[k+1] == '"' {
				b.WriteByte('"')
				k++
				continue
			}
			return b.String(), k + 1, true
		}
		return "", 0, false
	}
	a, at, ok := part(0)
	if ok && at < len(s) && s[at] == '.' {
		if b, end, ok := part(at + 1); ok && end == len(s) {
			return a, b
		}
	}
	return splitTable(s)
}

// SequenceStaticSQL reads what does not depend on a privilege: the increment, the minimum and the maximum of a sequence, by schema and name (unquoted). No row: the
// sequence is not there.
const SequenceStaticSQL = `SELECT increment_by::text, min_value::text, max_value::text FROM pg_catalog.pg_sequences WHERE schemaname = $1 AND sequencename = $2`

// SequenceValueSQL reads the value of one sequence: last_value and is_called (review F3). pg_sequences.last_value is NULL both for a sequence that was never called and
// for a role that may not read it, so it cannot tell them apart; reading the sequence itself can: it answers or it fails. It is the same on every major version.
func SequenceValueSQL(name string) (string, error) {
	schema, n := splitSequenceName(name)
	q, err := sqlx.QualifiedIdent(schema, n)
	if err != nil {
		return "", err
	}
	return "SELECT last_value::text, is_called::text FROM " + q.String(), nil
}

// SequenceState is one sequence as a server reports it.
type SequenceState struct {
	Name      string // schema.name, unquoted
	Found     bool
	Called    bool  // the sequence has handed out its last_value (is_called); false after RESTART or setval(..., false): the next value is last_value
	Last      int64 // last_value
	Increment int64
	Min, Max  int64
	// Err is a failure to read this sequence (a privilege, a statement); it never means "unused".
	Err error
}

// ReadSequence reads one sequence through a function that runs a query and gives its rows as text. A failure of the value query is Err of the state, so one sequence
// that cannot be read does not hide the others; a failure of the first query is returned (the session is broken).
func ReadSequence(ctx context.Context, name string, rows func(ctx context.Context, sql string, args ...any) ([][]string, error)) (SequenceState, error) {
	st := SequenceState{Name: name}
	schema, n := splitSequenceName(name)
	static, err := rows(ctx, SequenceStaticSQL, schema, n)
	if err != nil {
		return st, err
	}
	if len(static) == 0 {
		return st, nil
	}
	if len(static) != 1 || len(static[0]) != 3 {
		return st, errors.New("livetransfer: the shape of a sequence is not one row of three")
	}
	if st.Increment, err = strconv.ParseInt(static[0][0], 10, 64); err != nil {
		return st, err
	}
	if st.Min, err = strconv.ParseInt(static[0][1], 10, 64); err != nil {
		return st, err
	}
	if st.Max, err = strconv.ParseInt(static[0][2], 10, 64); err != nil {
		return st, err
	}
	st.Found = true
	q, err := SequenceValueSQL(name)
	if err != nil {
		st.Err = err
		return st, nil
	}
	vals, err := rows(ctx, q)
	if err != nil {
		st.Err = fmt.Errorf("the value of the sequence cannot be read: %w", err)
		return st, nil
	}
	if len(vals) != 1 || len(vals[0]) != 2 {
		st.Err = errors.New("the value of the sequence is not one row of two")
		return st, nil
	}
	if st.Last, err = strconv.ParseInt(vals[0][0], 10, 64); err != nil {
		st.Err = err
		return st, nil
	}
	st.Called = vals[0][1] == "true"
	return st, nil
}

// Handed is the last value that the sequence handed out; an uncalled sequence has handed out the one before its last_value.
func (s SequenceState) Handed() int64 {
	if s.Called {
		return s.Last
	}
	if s.Increment > 0 && s.Last < math.MinInt64+s.Increment {
		return math.MinInt64
	}
	if s.Increment < 0 && s.Last > math.MaxInt64+s.Increment {
		return math.MaxInt64
	}
	return s.Last - s.Increment
}

// ahead says whether a is ahead of b in the direction of the sequence (a descending sequence counts down).
func ahead(a, b, increment int64) bool {
	if increment < 0 {
		return a < b
	}
	return a > b
}

// WantedSequenceValue is the value that the target's sequence is set to: the value that is furthest along in the direction of the increment of what the groups handed
// out, plus SequenceMargin increments, held inside the limits of the sequence. A group that does not have the sequence is a group where it is not (a local table sits on
// one group); ok is false when no group has it. A group that has it and cannot be read, or the groups disagreeing on the shape, is an error for this sequence.
func WantedSequenceValue(groups []SequenceState) (value int64, ok bool, err error) {
	var best *SequenceState
	for i := range groups {
		g := &groups[i]
		if !g.Found {
			continue
		}
		if g.Err != nil {
			return 0, false, fmt.Errorf("the sequence %s: %w", g.Name, g.Err)
		}
		if g.Increment == 0 {
			return 0, false, fmt.Errorf("%w: the sequence %s has no increment", ErrPlan, g.Name)
		}
		if best != nil && (g.Increment != best.Increment || g.Min != best.Min || g.Max != best.Max) {
			return 0, false, fmt.Errorf("%w: the sequence %s differs between groups", ErrPlan, g.Name)
		}
		if best == nil || ahead(g.Handed(), best.Handed(), g.Increment) {
			best = g
		}
	}
	if best == nil {
		return 0, false, nil
	}
	return addMargin(best.Handed(), best.Increment, best.Min, best.Max), true, nil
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
const TableSequencesSQL = `SELECT DISTINCT pg_catalog.quote_ident(n.nspname) || '.' || pg_catalog.quote_ident(c.relname)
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

// SetSequence is the statement that sets a sequence of the target: the next value after the given one is the one after it (is_called true).
func SetSequence(name string, value int64) (Stmt, error) {
	schema, n := splitSequenceName(name)
	q, err := sqlx.QualifiedIdent(schema, n)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "SELECT pg_catalog.setval($1::regclass, $2, true)", Args: []any{q.String(), value}}, nil
}

// The outcomes of the setting of one sequence.
const (
	SeqSet       = "set"       // the target was behind and is set now
	SeqUnchanged = "unchanged" // the target is ahead already
	SeqSkipped   = "skipped"   // no group has the sequence (a sequence of the target only)
	SeqFailed    = "failed"
)

// SequenceResult is what happened to one sequence.
type SequenceResult struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
	Value   int64  `json:"value,omitempty"` // the value that the target was set to (set), or the value that the groups need (unchanged)
	Detail  string `json:"detail,omitempty"`
}

// SyncResult is the result of one setting of the sequences.
type SyncResult struct {
	Results []SequenceResult `json:"results"`
}

// Failed returns the failures.
func (s SyncResult) Failed() []SequenceResult {
	var out []SequenceResult
	for _, r := range s.Results {
		if r.Outcome == SeqFailed {
			out = append(out, r)
		}
	}
	return out
}

// Summary is "ok" or the first failure with its sequence (the text that the record keeps).
func (s SyncResult) Summary() string {
	if f := s.Failed(); len(f) > 0 {
		return fmt.Sprintf("%d of %d failed, first: %s: %s", len(f), len(s.Results), f[0].Name, f[0].Detail)
	}
	return "ok"
}

// SyncSequences sets the carried sequences of the target ahead of what every group handed out (review F2, F3). Every sequence is handled on its own: one that is on some
// groups only, or that fails, never keeps another from being set. The result says what happened to each; the error is non-nil when any failed, or when nothing could be read
// (the session of the target or of a group is broken). A value is never lowered.
func (r *OutRun) SyncSequences(ctx context.Context) (SyncResult, error) {
	var res SyncResult
	quoted := make([]string, 0, len(r.Tables))
	for _, t := range r.Tables {
		q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
		if err != nil {
			return res, err
		}
		quoted = append(quoted, q.String())
	}
	names, err := r.Target.TableSequences(ctx, quoted)
	if err != nil {
		return res, err
	}
	if len(names) == 0 {
		return res, nil
	}
	perGroup := map[string][]SequenceState{}
	for _, g := range r.Groups {
		sts, err := r.Source.Sequences(ctx, g.Group, names)
		if err != nil {
			return res, err
		}
		if len(sts) != len(names) {
			return res, errors.New("livetransfer: a group did not report every sequence")
		}
		for _, s := range sts {
			perGroup[s.Name] = append(perGroup[s.Name], s)
		}
	}
	have, err := r.Target.Sequences(ctx, names)
	if err != nil {
		return res, err
	}
	cur := map[string]SequenceState{}
	for _, s := range have {
		cur[s.Name] = s
	}
	fail := func(n string, err error) {
		res.Results = append(res.Results, SequenceResult{Name: n, Outcome: SeqFailed, Detail: err.Error()})
	}
	for _, n := range names {
		v, ok, err := WantedSequenceValue(perGroup[n])
		if err != nil {
			fail(n, err)
			continue
		}
		if !ok {
			res.Results = append(res.Results, SequenceResult{Name: n, Outcome: SeqSkipped, Detail: "no group has the sequence"})
			continue
		}
		t, found := cur[n]
		switch {
		case !found || !t.Found:
			fail(n, fmt.Errorf("%w: the sequence is not on the target", ErrPlan))
			continue
		case t.Err != nil:
			fail(n, t.Err)
			continue
		}
		if !ahead(v, t.Handed(), t.Increment) {
			res.Results = append(res.Results, SequenceResult{Name: n, Outcome: SeqUnchanged, Value: v}) // never lowered
			continue
		}
		st, err := SetSequence(n, v)
		if err == nil {
			err = r.Target.Exec(ctx, st)
		}
		if err != nil {
			fail(n, err)
			continue
		}
		res.Results = append(res.Results, SequenceResult{Name: n, Outcome: SeqSet, Value: v})
	}
	if f := res.Failed(); len(f) > 0 {
		return res, fmt.Errorf("livetransfer: %s", res.Summary())
	}
	return res, nil
}

// SequencesRecorder keeps the last setting of the sequences in the record of the transfer (review F4): when it was made and "ok" or the first failure. The keeper reads it
// to raise liveTransferSequencesFailed and the transfer shows it.
type SequencesRecorder interface {
	RecordSequences(ctx context.Context, id int64, at time.Time, res SyncResult, err error) error
}

// RecordsSequences is SequencesRecorder over the system database (the progress of the record).
type RecordsSequences struct{ Records Records }

// RecordSequences implements SequencesRecorder.
func (r RecordsSequences) RecordSequences(ctx context.Context, id int64, at time.Time, res SyncResult, err error) error {
	result := res.Summary()
	if err != nil && len(res.Failed()) == 0 {
		result = "failed: " + SequenceErrorCode(err)
	}
	ok := err == nil
	return r.Records.Run(ctx, func(tx pgx.Tx) error {
		_, e := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = jsonb_set(coalesce(progress, '{}'::jsonb), '{sequences}', jsonb_build_object('at', $2::timestamptz, 'result', $3::text, 'ok', $4::boolean)) WHERE transfer_id = $1`, id, at, result, ok)
		return e
	})
}

// SequenceErrorCode is a short text of an error of a setting: the code of a target, "target_unreachable", or the plain error (made of names of this cluster).
func SequenceErrorCode(err error) string {
	var te *TargetError
	if errors.As(err, &te) {
		return "target " + te.Code
	}
	if errors.Is(err, ErrTargetGone) {
		return "target_unreachable"
	}
	return err.Error()
}
