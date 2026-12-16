// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package applier is the statement planner and the rules of the applier of phases 24 and 25 (live-transfer design section 11, cdc design section 5), over the
// common change-event format of internal/cce. It is pure: it turns the transactions of one cluster transaction into the statements to run, and connects to nothing.
//
// Two paths per table (design section 24, "Results of the gating trials"): PathNet, the plan by the net effect on every key, which the throughput gate needs
// (the router refuses UPDATE ... FROM unnest and DELETE ... USING unnest), and PathRowwise, the plan in the order of the source with one-row updates, which keeps
// the row and fires the triggers of an UPDATE. A table takes PathRowwise when the net effect would not be the same for the target (see ChoosePath).
package applier

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Path is how the changes of a table are written.
type Path int

const (
	// PathNet writes the end state of every key of a cluster transaction: a delete of the keys that go or change and one batch insert of the new and changed rows.
	PathNet Path = iota
	// PathRowwise writes every change in the order of the source: consecutive inserts merge, an update is one statement, a delete run is one statement.
	PathRowwise
)

func (p Path) String() string {
	if p == PathNet {
		return "net"
	}
	return "rowwise"
}

// TargetFacts is what the applier knows of the target table, read once from the catalog of the target (by the preflight and again at the start of the stream).
type TargetFacts struct {
	// ReferencedByForeignKey: a foreign key points at this table or starts from it (the keys exist on the target only after a cutover that failed and let the stream start again: a child written by net effect after its parent was deleted would break the key; review H4) (any action: a delete of the parent cascades, nulls, or is refused).
	ReferencedByForeignKey bool
	// HasUserTriggers: a trigger that is neither an internal one (a foreign key's) nor the mirror guard (IsGuardTrigger) is on the table.
	HasUserTriggers bool
	// ExtraColumns: the table has a column that the stream does not carry and that is not generated (a column added on the target keeps its value in an UPDATE
	// and gets its default in an insert).
	ExtraColumns bool
	// AppendOnly: the table does not take an UPDATE or a DELETE (columnar).
	AppendOnly bool
	// Ledger: the table is a ledger table; every row version is recorded by the ledger.
	Ledger bool
	// HasRules: a rule on the table.
	HasRules bool
}

// Choice is the path of a table and the reason, which the report of the transfer shows.
type Choice struct {
	Path   Path
	Reason string
	// Refused is set when the table cannot be written at all by an applier that updates (an append-only table that the stream updates or deletes from).
	Refused bool
}

// ChoosePath decides the path of a table. PathNet needs that nothing on the target can tell a delete and an insert from an update: no foreign key that points at the
// table (a cascade, a set null or a refusal would follow the delete), no user trigger (an UPDATE trigger would not fire and a DELETE and an INSERT trigger would),
// no ledger (the history would record a delete and an insert), no column the stream does not carry, no rule. An append-only table is refused for updates and deletes.
func ChoosePath(f TargetFacts) Choice {
	switch {
	case f.AppendOnly:
		return Choice{Path: PathRowwise, Refused: true, Reason: "append_only_table"}
	case f.ReferencedByForeignKey:
		return Choice{Path: PathRowwise, Reason: "referenced_by_foreign_key"}
	case f.HasUserTriggers:
		return Choice{Path: PathRowwise, Reason: "user_triggers"}
	case f.Ledger:
		return Choice{Path: PathRowwise, Reason: "ledger_table"}
	case f.ExtraColumns:
		return Choice{Path: PathRowwise, Reason: "target_has_extra_columns"}
	case f.HasRules:
		return Choice{Path: PathRowwise, Reason: "rules"}
	}
	return Choice{Path: PathNet, Reason: "no_dependency_on_the_row"}
}

// Table is a table of the plan: the structure the stream carries, the name on the target, the type of every column as the target writes it and the path.
type Table struct {
	Structure *cce.Structure
	// Schema and Name are the target's.
	Schema, Name string
	// Types[i] is the type of column i on the target, written as the catalog prints it; it is the cast of the text values.
	Types []string
	Path  Path
	// SkipThrough is the position (cce.Position.Order) of the table's copy: an event of a transaction whose position is at or below it is in the copy already and is dropped
	// (design section 11, rule Decide). Empty: nothing is dropped.
	SkipThrough []byte
	// Lenient is set while a table of a mirror is being snapshotted (design E3): a delete of a row that is not there yet is not the anomaly row_missing, because the row
	// may still arrive with a chunk (and a chunk that read it later does not carry it).
	Lenient bool
	// Values: the target is a reference table, whose write runs on every node and so cannot convert a text through its text form (the router refuses a CoerceViaIO
	// in it): the insert is a VALUES list of typed parameters in place of the unnest of text arrays.
	Values bool
}

// Stmt is a statement of the plan.
type Stmt struct {
	SQL  string
	Args []any
	// Rows is the number of rows the statement must affect (the keys it carries); a different count is the anomaly row_missing.
	Rows int64
	// Kind is 'c' (insert), 'u', 'd', or 't'.
	Kind  byte
	Table string
}

// Errors of the plan.
var (
	ErrPlan = errors.New("applier: the plan cannot be made")
	// ErrNoKey: the table has no key, so a change cannot be matched (rule T-key).
	ErrNoKey = fmt.Errorf("%w: the table has no key", ErrPlan)
	// ErrNotAnnounced: an event of a structure the plan does not know. It is not a deterministic error: a table that was blocked when its structure came (and is
	// released by the truncate of the same stream) is planned on the next start, so the run is started again.
	ErrNotAnnounced = errors.New("applier: an event for a structure that was not announced")
)

var typeRe = regexp.MustCompile(`^[A-Za-z_"][A-Za-z0-9_ .,()\[\]"]{0,127}$`)

// typeOK says that a type name, as the catalog prints it, can be written into a cast: words, dots, brackets and the arguments of the type, and a part in double quotes (a user type with a
// capital letter, public."MyEnum", or the type "char"); a quoted part holds letters, digits, underscore, space, dollar and dot only, so no quote can end early and nothing else is hidden in it.
func typeOK(t string) bool {
	if !typeRe.MatchString(t) || strings.Contains(t, "--") {
		return false
	}
	in := false
	depth := 0
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case c == '"':
			if i > 0 && t[i-1] == '"' {
				return false // an empty or doubled quote
			}
			in = !in
		case !in && c == '(':
			depth++
		case !in && c == ')':
			if depth--; depth < 0 {
				return false
			}
		case in && !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == ' ' || c == '$' || c == '.'):
			return false
		}
	}
	return !in && depth == 0
}

// Planner holds the tables of one stream and the limit of a statement.
type Planner struct {
	Tables map[int]*Table // by structure id
	// BatchRows is the largest number of rows of one statement (applyBatchRows).
	BatchRows int
}

func (p *Planner) rows() int {
	if p.BatchRows <= 0 {
		return 1000
	}
	return p.BatchRows
}

// Plan makes the statements of one cluster transaction from the source transactions it carries, in the order of the source.
func (p *Planner) Plan(txns []*cce.Txn) ([]Stmt, error) {
	type tstate struct {
		t     *Table
		net   *netTable
		order int
	}
	states := map[int]*tstate{}
	var out []Stmt
	var rowwise *rowRun
	flushRow := func() error {
		if rowwise == nil {
			return nil
		}
		err := rowwise.flush(&out, p.rows())
		rowwise = nil
		return err
	}
	var netOrder []int
	for _, tx := range txns {
		if err := tx.EachEvent(func(evp *cce.Event) error {
			ev := *evp // a spooled event is valid during the call only; the plan keeps what it needs
			t := p.Tables[ev.StructureID]
			if t == nil {
				return fmt.Errorf("%w: structure %d", ErrNotAnnounced, ev.StructureID)
			}
			if len(t.SkipThrough) > 0 && bytes.Compare(tx.Position.Order, t.SkipThrough) <= 0 {
				return nil
			}
			if ev.Op == cce.OpTruncate {
				if err := flushRow(); err != nil {
					return err
				}
				q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
				if err != nil {
					return err
				}
				// a truncate ends the net effect of the table so far: what came before it is gone
				if st := states[ev.StructureID]; st != nil {
					st.net = nil
				}
				out = append(out, Stmt{SQL: "TRUNCATE " + q.String(), Kind: 't', Table: t.Schema + "." + t.Name, Rows: -1})
				return nil
			}
			if len(t.Structure.Key()) == 0 {
				// a table without a key is insert-only (acknowledged at the start): an insert is written as it comes, a change that needs a key stops the applier
				if ev.Op != cce.OpInsert && ev.Op != cce.OpRead {
					return fmt.Errorf("%w: %s", ErrNoKey, t.Structure.Table)
				}
				if err := flushRow(); err != nil {
					return err
				}
				in, err := insertStmt(t, []cce.Row{ev.After})
				if err != nil {
					return err
				}
				out = append(out, in)
				return nil
			}
			if t.Path == PathRowwise {
				if rowwise != nil && rowwise.table != t {
					if err := flushRow(); err != nil {
						return err
					}
				}
				if rowwise == nil {
					rowwise = &rowRun{table: t}
				}
				if err := rowwise.add(ev, &out, p.rows()); err != nil {
					return err
				}
				return nil
			}
			st := states[ev.StructureID]
			if st == nil {
				st = &tstate{t: t}
				states[ev.StructureID] = st
			}
			// One table can come under two structures (the incremental snapshot sends its chunks under a copy of the structure of the stream, cdcnative.Merger.close). Each
			// structure has its own net effect, and the nets are written in the order in which they began, so a later event of one structure could be written before an earlier
			// event of the other for the same key (a chunk row of a key that the stream moved afterwards came back after the move). The net of the other structure of this table
			// is therefore written first and starts again when its structure comes back: the statements of one table keep the order of the source.
			kept := netOrder[:0:0]
			for _, id := range netOrder {
				o := states[id]
				if id != ev.StructureID && o != nil && o.net != nil && o.t.Schema == t.Schema && o.t.Name == t.Name {
					ss, err := o.net.stmts(p.rows())
					if err != nil {
						return err
					}
					out = append(out, ss...)
					o.net = nil
					continue
				}
				kept = append(kept, id)
			}
			netOrder = kept
			if st.net == nil {
				st.net = newNetTable(t)
				if !contains(netOrder, ev.StructureID) {
					netOrder = append(netOrder, ev.StructureID)
				}
			}
			if err := st.net.add(ev); err != nil {
				return err
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if err := flushRow(); err != nil {
		return nil, err
	}
	for _, id := range netOrder {
		st := states[id]
		if st.net == nil {
			continue
		}
		s, err := st.net.stmts(p.rows())
		if err != nil {
			return nil, err
		}
		out = append(out, s...)
	}
	return out, nil
}

func contains(a []int, v int) bool {
	for _, x := range a {
		if x == v {
			return true
		}
	}
	return false
}

// keyOf is the text key of a row: the key columns' values joined with a separator that cannot occur in the canonical text of a value (NUL is an error there).
func keyOf(s *cce.Structure, r cce.Row) (string, error) {
	var b strings.Builder
	for _, i := range s.Key() {
		if i >= len(r) || r[i].State != cce.Text {
			return "", fmt.Errorf("%w: a key column is null or missing in the row", ErrPlan)
		}
		b.WriteString(r[i].S)
		b.WriteByte(0)
	}
	return b.String(), nil
}

func keyParts(s *cce.Structure, r cce.Row) []string {
	var out []string
	for _, i := range s.Key() {
		out = append(out, r[i].S)
	}
	return out
}

// ---------------------------------------------------------------------------------------------------- the plan by net effect

type netKind byte

const (
	nkInsert  netKind = 'i' // a key that is new in this cluster transaction
	nkReplace netKind = 'r' // a key that exists and whose row is replaced by this row: a delete of the key and an insert
	nkDelete  netKind = 'd'
	nkPartial netKind = 'p' // an update that did not carry every column: a one-row UPDATE of the columns that were sent
)

type netEntry struct {
	kind netKind
	row  cce.Row // the full row for i and r; the sent columns (Unavailable for the others) for p
	key  []string
	// upsert marks a replace that came from a snapshot row (OpRead): the delete of its key is not counted.
	upsert bool
}

type netTable struct {
	t       *Table
	entries map[string]*netEntry
	order   []string
}

func newNetTable(t *Table) *netTable { return &netTable{t: t, entries: map[string]*netEntry{}} }

func hasUnavailable(r cce.Row) bool {
	for _, v := range r {
		if v.State == cce.Unavailable {
			return true
		}
	}
	return false
}

// overlay returns base with every column that new carries (not Unavailable).
func overlay(base, new cce.Row) cce.Row {
	out := make(cce.Row, len(base))
	copy(out, base)
	for i, v := range new {
		if v.State != cce.Unavailable && i < len(out) {
			out[i] = v
		}
	}
	return out
}

func (n *netTable) put(k string, e *netEntry) {
	if _, ok := n.entries[k]; !ok {
		n.order = append(n.order, k)
	}
	n.entries[k] = e
}

func (n *netTable) add(ev cce.Event) error {
	s := n.t.Structure
	switch ev.Op {
	case cce.OpInsert, cce.OpRead:
		k, err := keyOf(s, ev.After)
		if err != nil {
			return err
		}
		if hasUnavailable(ev.After) {
			return fmt.Errorf("%w: an insert with a value that was not sent", ErrPlan)
		}
		// a read row of a snapshot is an upsert: a replace
		cur := n.entries[k]
		switch {
		case ev.Op == cce.OpRead:
			n.put(k, &netEntry{kind: nkReplace, row: ev.After, key: keyParts(s, ev.After), upsert: true})
		case cur != nil && cur.kind == nkDelete:
			n.put(k, &netEntry{kind: nkReplace, row: ev.After, key: cur.key})
		case cur != nil:
			return fmt.Errorf("%w: unexpected_duplicate: key inserted twice in one cluster transaction", ErrPlan)
		default:
			n.put(k, &netEntry{kind: nkInsert, row: ev.After, key: keyParts(s, ev.After)})
		}
	case cce.OpUpdate:
		nk, err := keyOf(s, ev.After)
		if err != nil {
			return err
		}
		ok := nk
		if ev.Before != nil {
			if ok, err = keyOf(s, ev.Before); err != nil {
				return err
			}
		}
		if ok != nk { // the key changed: a delete of the old key and an insert of the new one
			if hasUnavailable(ev.After) {
				return fmt.Errorf("%w: an update that changes the key and does not carry every column", ErrPlan)
			}
			if err := n.add(cce.Event{Op: cce.OpDelete, StructureID: ev.StructureID, Before: ev.Before}); err != nil {
				return err
			}
			return n.add(cce.Event{Op: cce.OpInsert, StructureID: ev.StructureID, After: ev.After})
		}
		cur := n.entries[nk]
		switch {
		case cur == nil:
			if hasUnavailable(ev.After) {
				n.put(nk, &netEntry{kind: nkPartial, row: ev.After, key: keyParts(s, ev.After)})
			} else {
				n.put(nk, &netEntry{kind: nkReplace, row: ev.After, key: keyParts(s, ev.After)})
			}
		case cur.kind == nkInsert || cur.kind == nkReplace:
			cur.row = overlay(cur.row, ev.After)
		case cur.kind == nkPartial:
			if hasUnavailable(ev.After) {
				cur.row = overlayKeepUnavail(cur.row, ev.After)
			} else {
				n.put(nk, &netEntry{kind: nkReplace, row: ev.After, key: cur.key})
			}
		case cur.kind == nkDelete:
			return fmt.Errorf("%w: row_missing: update of a key deleted earlier in the cluster transaction", ErrPlan)
		}
	case cce.OpDelete:
		row := ev.Before
		if row == nil {
			row = ev.After
		}
		k, err := keyOf(s, row)
		if err != nil {
			return err
		}
		cur := n.entries[k]
		switch {
		case cur != nil && cur.kind == nkInsert:
			delete(n.entries, k) // the key came and went inside the transaction
			for i, o := range n.order {
				if o == k {
					n.order = append(n.order[:i], n.order[i+1:]...)
					break
				}
			}
		case cur != nil && cur.kind == nkDelete:
			return fmt.Errorf("%w: row_missing: key deleted twice in one cluster transaction", ErrPlan)
		default:
			n.put(k, &netEntry{kind: nkDelete, key: keyParts(s, row)})
		}
	default:
		return fmt.Errorf("%w: operation %q", ErrPlan, string(ev.Op))
	}
	return nil
}

// overlayKeepUnavail merges two partial rows: later columns win, a column neither sent stays Unavailable.
func overlayKeepUnavail(base, new cce.Row) cce.Row {
	out := make(cce.Row, len(base))
	copy(out, base)
	for i, v := range new {
		if v.State != cce.Unavailable {
			out[i] = v
		}
	}
	return out
}

func (n *netTable) stmts(batch int) ([]Stmt, error) {
	t := n.t
	var del, rep [][]string
	var ins []cce.Row
	var part []*netEntry
	for _, k := range n.order {
		e := n.entries[k]
		switch e.kind {
		case nkDelete:
			del = append(del, e.key)
		case nkReplace:
			// a replace from a snapshot row is an upsert (design E3: the portable form is a delete of the key and an insert): the delete may find no row, so its count
			// is not checked; so is any replace while the table is being snapshotted
			if e.upsert || t.Lenient {
				rep = append(rep, e.key)
			} else {
				del = append(del, e.key)
			}
			ins = append(ins, e.row)
		case nkInsert:
			ins = append(ins, e.row)
		case nkPartial:
			part = append(part, e)
		}
	}
	var out []Stmt
	for _, run := range []struct {
		keys    [][]string
		checked bool
	}{{del, !t.Lenient}, {rep, false}} {
		keys := run.keys
		for len(keys) > 0 {
			c := min(batch, len(keys))
			s, err := deleteStmts(t, keys[:c])
			if err != nil {
				return nil, err
			}
			if !run.checked {
				for i := range s {
					s[i].Rows = -1
				}
			}
			out = append(out, s...)
			keys = keys[c:]
		}
	}
	for len(ins) > 0 {
		c := min(batch, len(ins))
		s, err := insertStmt(t, ins[:c])
		if err != nil {
			return nil, err
		}
		out = append(out, s)
		ins = ins[c:]
	}
	for _, e := range part {
		s, err := updateStmt(t, e.row)
		if err != nil {
			return nil, err
		}
		if t.Lenient {
			s.Rows = -1
		}
		out = append(out, s)
	}
	return out, nil
}

// ---------------------------------------------------------------------------------------------------- the plan in the order of the source

type rowRun struct {
	table *Table
	kind  cce.Op
	rows  []cce.Row
	keys  map[string]bool
}

func (r *rowRun) flush(out *[]Stmt, batch int) error {
	if len(r.rows) == 0 {
		return nil
	}
	switch r.kind {
	case cce.OpRead:
		// a row of a snapshot is an upsert (design E3): the delete of its key may find nothing (the stream may have written the row already, or not yet)
		var keys [][]string
		for _, row := range r.rows {
			keys = append(keys, keyParts(r.table.Structure, row))
		}
		for len(keys) > 0 {
			c := min(batch, len(keys))
			s, err := deleteStmts(r.table, keys[:c])
			if err != nil {
				return err
			}
			for i := range s {
				s[i].Rows = -1
			}
			*out = append(*out, s...)
			keys = keys[c:]
		}
		fallthrough
	case cce.OpInsert:
		rows := r.rows
		for len(rows) > 0 {
			c := min(batch, len(rows))
			s, err := insertStmt(r.table, rows[:c])
			if err != nil {
				return err
			}
			*out = append(*out, s)
			rows = rows[c:]
		}
	case cce.OpDelete:
		var keys [][]string
		for _, row := range r.rows {
			keys = append(keys, keyParts(r.table.Structure, row))
		}
		for len(keys) > 0 {
			c := min(batch, len(keys))
			s, err := deleteStmts(r.table, keys[:c])
			if err != nil {
				return err
			}
			if r.table.Lenient { // a delete of a row that is not copied yet (design E3)
				for i := range s {
					s[i].Rows = -1
				}
			}
			*out = append(*out, s...)
			keys = keys[c:]
		}
	}
	r.rows, r.keys = nil, nil
	return nil
}

// add takes one event of a rowwise table. A run of inserts or deletes ends at a change of kind and at the first key that is in it already.
func (r *rowRun) add(ev cce.Event, out *[]Stmt, batch int) error {
	s := r.table.Structure
	kind := ev.Op
	switch ev.Op {
	case cce.OpUpdate:
		if err := r.flush(out, batch); err != nil {
			return err
		}
		if ev.Before != nil {
			ok, err := keyOf(s, ev.Before)
			if err != nil {
				return err
			}
			nk, err := keyOf(s, ev.After)
			if err != nil {
				return err
			}
			if ok != nk { // the key changed: delete the old key, insert the new row in order
				if hasUnavailable(ev.After) {
					return fmt.Errorf("%w: an update that changes the key and does not carry every column", ErrPlan)
				}
				st, err := deleteStmts(r.table, [][]string{keyParts(s, ev.Before)})
				if err != nil {
					return err
				}
				*out = append(*out, st...)
				in, err := insertStmt(r.table, []cce.Row{ev.After})
				if err != nil {
					return err
				}
				*out = append(*out, in)
				return nil
			}
		}
		if r.table.Lenient && !hasUnavailable(ev.After) {
			// the table is being snapshotted (design E3): the row may not be copied yet, so the update is an upsert (a delete of the key that may find nothing, then the insert)
			st, err := deleteStmts(r.table, [][]string{keyParts(s, ev.After)})
			if err != nil {
				return err
			}
			for i := range st {
				st[i].Rows = -1
			}
			*out = append(*out, st...)
			in, err := insertStmt(r.table, []cce.Row{ev.After})
			if err != nil {
				return err
			}
			*out = append(*out, in)
			return nil
		}
		st, err := updateStmt(r.table, ev.After)
		if err != nil {
			return err
		}
		if r.table.Lenient {
			st.Rows = -1
		}
		*out = append(*out, st)
		return nil
	case cce.OpInsert, cce.OpRead, cce.OpDelete:
		row := ev.After
		if ev.Op == cce.OpDelete {
			row = ev.Before
			if row == nil {
				row = ev.After
			}
		}
		k, err := keyOf(s, row)
		if err != nil {
			return err
		}
		if len(r.rows) > 0 && (r.kind != kind || r.keys[k]) {
			if err := r.flush(out, batch); err != nil {
				return err
			}
		}
		if r.keys == nil {
			r.keys = map[string]bool{}
		}
		r.kind = kind
		r.keys[k] = true
		r.rows = append(r.rows, row)
		return nil
	}
	return fmt.Errorf("%w: operation %q", ErrPlan, string(ev.Op))
}

// ---------------------------------------------------------------------------------------------------- the statements

// carried are the columns that are written: every column of the structure that is not generated.
func carried(t *Table) []int {
	var idx []int
	for i, c := range t.Structure.Columns {
		if !c.Generated {
			idx = append(idx, i)
		}
	}
	return idx
}

func colType(t *Table, i int) (string, error) {
	if i >= len(t.Types) || !typeOK(t.Types[i]) {
		return "", fmt.Errorf("%w: column %d has a type that cannot be written", ErrPlan, i+1)
	}
	return t.Types[i], nil
}

func text(v cce.Value) *string {
	if v.State != cce.Text {
		return nil
	}
	s := v.S
	return &s
}

// insertStmt is INSERT ... SELECT ... FROM unnest(text arrays): the batch form of the router. Identity ALWAYS columns are written with OVERRIDING SYSTEM VALUE.
func insertStmt(t *Table, rows []cce.Row) (Stmt, error) {
	if t.Values {
		return insertValuesStmt(t, rows)
	}
	q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
	if err != nil {
		return Stmt{}, err
	}
	cols := carried(t)
	var names, casts, unn []string
	args := make([]any, 0, len(cols))
	for n, i := range cols {
		id, err := sqlx.NewIdent(t.Structure.Columns[i].Name)
		if err != nil {
			return Stmt{}, err
		}
		ty, err := colType(t, i)
		if err != nil {
			return Stmt{}, err
		}
		names = append(names, id.String())
		casts = append(casts, fmt.Sprintf("u.%s::%s", id, ty))
		unn = append(unn, fmt.Sprintf("$%d::text[]", n+1))
		col := make([]*string, len(rows))
		for j, r := range rows {
			if i >= len(r) {
				return Stmt{}, fmt.Errorf("%w: a row has %d values, the structure %d columns", ErrPlan, len(r), len(t.Structure.Columns))
			}
			if r[i].State == cce.Unavailable {
				return Stmt{}, fmt.Errorf("%w: a value that was not sent cannot be inserted", ErrPlan)
			}
			col[j] = text(r[i])
		}
		args = append(args, col)
	}
	return Stmt{SQL: fmt.Sprintf("INSERT INTO %s (%s) OVERRIDING SYSTEM VALUE SELECT %s FROM unnest(%s) AS u(%s)", q, strings.Join(names, ", "), strings.Join(casts, ", "), strings.Join(unn, ", "), strings.Join(names, ", ")),
		Args: args, Rows: int64(len(rows)), Kind: 'c', Table: t.Schema + "." + t.Name}, nil
}

// deleteStmts deletes by key. A single-column key is one statement `key = ANY($1::type[])` for the whole run. A composite key is one statement a key with the
// parts as constants (found by trial V4: the router refuses a disjunction of key parts and DELETE ... USING unnest, "this DELETE spans shard groups", and ships a
// delete whose key is a constant to the one group that owns it).
func deleteStmts(t *Table, keys [][]string) ([]Stmt, error) {
	q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
	if err != nil {
		return nil, err
	}
	kc := t.Structure.Key()
	name := t.Schema + "." + t.Name
	if len(kc) == 1 {
		id, err := sqlx.NewIdent(t.Structure.Columns[kc[0]].Name)
		if err != nil {
			return nil, err
		}
		ty, err := colType(t, kc[0])
		if err != nil {
			return nil, err
		}
		vals := make([]string, len(keys))
		for i, k := range keys {
			vals[i] = k[0]
		}
		return []Stmt{{SQL: fmt.Sprintf("DELETE FROM %s WHERE %s = ANY($1::%s[])", q, id, ty), Args: []any{vals}, Rows: int64(len(keys)), Kind: 'd', Table: name}}, nil
	}
	var out []Stmt
	for _, k := range keys {
		var parts []string
		var args []any
		for j, ci := range kc {
			id, err := sqlx.NewIdent(t.Structure.Columns[ci].Name)
			if err != nil {
				return nil, err
			}
			ty, err := colType(t, ci)
			if err != nil {
				return nil, err
			}
			args = append(args, k[j])
			parts = append(parts, fmt.Sprintf("%s = $%d::%s", id, len(args), ty))
		}
		out = append(out, Stmt{SQL: fmt.Sprintf("DELETE FROM %s WHERE %s", q, strings.Join(parts, " AND ")), Args: args, Rows: 1, Kind: 'd', Table: name})
	}
	return out, nil
}

// updateStmt is the one-row UPDATE of the columns that were sent (not Unavailable, not generated, not part of the key), found by the key.
func updateStmt(t *Table, row cce.Row) (Stmt, error) {
	q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
	if err != nil {
		return Stmt{}, err
	}
	var sets, conds []string
	var args []any
	isKey := map[int]bool{}
	for _, i := range t.Structure.Key() {
		isKey[i] = true
	}
	for _, i := range carried(t) {
		if isKey[i] || row[i].State == cce.Unavailable || t.Structure.Columns[i].IdentityAlways {
			continue
		}
		id, err := sqlx.NewIdent(t.Structure.Columns[i].Name)
		if err != nil {
			return Stmt{}, err
		}
		ty, err := colType(t, i)
		if err != nil {
			return Stmt{}, err
		}
		args = append(args, text(row[i]))
		sets = append(sets, fmt.Sprintf("%s = $%d::%s", id, len(args), ty))
	}
	for _, i := range t.Structure.Key() {
		id, err := sqlx.NewIdent(t.Structure.Columns[i].Name)
		if err != nil {
			return Stmt{}, err
		}
		ty, err := colType(t, i)
		if err != nil {
			return Stmt{}, err
		}
		args = append(args, row[i].S)
		conds = append(conds, fmt.Sprintf("%s = $%d::%s", id, len(args), ty))
	}
	if len(sets) == 0 { // only the key (or nothing the target keeps): the row must exist, nothing to change
		id, _ := sqlx.NewIdent(t.Structure.Columns[t.Structure.Key()[0]].Name)
		sets = append(sets, fmt.Sprintf("%s = %s", id, id))
	}
	return Stmt{SQL: fmt.Sprintf("UPDATE %s SET %s WHERE %s", q, strings.Join(sets, ", "), strings.Join(conds, " AND ")), Args: args, Rows: 1, Kind: 'u', Table: t.Schema + "." + t.Name}, nil
}

// GuardTriggerName is the name of the trigger that the mirror of phase 25 puts on every mirrored table (it refuses a write of any role but the applier's). It tests
// who writes and never what the operation is, so it does not make a table rowwise: the reader of TargetFacts leaves triggers of this name out of HasUserTriggers.
const GuardTriggerName = "kingres_mirror_guard"

// IsGuardTrigger reports whether a trigger of the target is the mirror guard.
func IsGuardTrigger(name string) bool { return name == GuardTriggerName }

// insertValuesStmt is INSERT ... VALUES ($1::type, ...), ... : the form for a reference table, where every parameter is typed by its cast and no value is converted
// through its text form (the write of a reference table runs on every node and is shipped only if nothing in it depends on the session's settings).
func insertValuesStmt(t *Table, rows []cce.Row) (Stmt, error) {
	q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
	if err != nil {
		return Stmt{}, err
	}
	cols := carried(t)
	if len(rows)*len(cols) > 65000 {
		return Stmt{}, fmt.Errorf("%w: %d rows of %d columns are more parameters than a statement takes", ErrPlan, len(rows), len(cols))
	}
	var names []string
	var types []string
	for _, i := range cols {
		id, err := sqlx.NewIdent(t.Structure.Columns[i].Name)
		if err != nil {
			return Stmt{}, err
		}
		ty, err := colType(t, i)
		if err != nil {
			return Stmt{}, err
		}
		names = append(names, id.String())
		types = append(types, ty)
	}
	var args []any
	var tuples []string
	for _, r := range rows {
		var ph []string
		for n, i := range cols {
			if i >= len(r) {
				return Stmt{}, fmt.Errorf("%w: a row has %d values, the structure %d columns", ErrPlan, len(r), len(t.Structure.Columns))
			}
			if r[i].State == cce.Unavailable {
				return Stmt{}, fmt.Errorf("%w: a value that was not sent cannot be inserted", ErrPlan)
			}
			args = append(args, text(r[i]))
			ph = append(ph, fmt.Sprintf("$%d::%s", len(args), types[n]))
		}
		tuples = append(tuples, "("+strings.Join(ph, ", ")+")")
	}
	return Stmt{SQL: fmt.Sprintf("INSERT INTO %s (%s) OVERRIDING SYSTEM VALUE VALUES %s", q, strings.Join(names, ", "), strings.Join(tuples, ", ")),
		Args: args, Rows: int64(len(rows)), Kind: 'c', Table: t.Schema + "." + t.Name}, nil
}
