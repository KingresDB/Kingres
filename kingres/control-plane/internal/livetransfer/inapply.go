// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The applier's rules and statements (design section 11, rules R9 and R17), as text and pure functions: which source transaction is
// applied, how a transaction is fenced against an applier of an older leader, how far the slot may be acknowledged, and the batch
// statements. Nothing here connects.

// Action is what the applier does with one source transaction.
type Action int

const (
	// Apply the changes of the table.
	ActApply Action = iota
	// Skip: the change is already in the copy of the table, or in a cluster transaction that committed.
	ActSkip
)

// Decide says what to do with the changes of one table in a source transaction whose commit ends at commitEnd. A change at or below the
// copy position of the table is in the copy already; a change at or below the progress row was applied by a transaction that
// committed. Both are skipped; anything above both is applied, so no change is lost and none is applied twice.
func Decide(commitEnd, copyLSN, progress LSN) Action {
	if commitEnd <= copyLSN || commitEnd <= progress {
		return ActSkip
	}
	return ActApply
}

// ErrFenced is the reason a cluster transaction is aborted by the fence.
var ErrFenced = errors.New("livetransfer: the applier is fenced")

// FenceFirst is the first statement of every cluster transaction of the applier: a locking read of the progress row, which waits for an
// in-doubt two-phase transaction of an earlier applier (a plain read would be an MVCC read and would see the old value).
func FenceFirst(transferID int64) Stmt {
	return Stmt{SQL: "SELECT commit_lsn, term FROM kingres_transfer.progress WHERE transfer_id = $1 FOR UPDATE", Args: []any{transferID}}
}

// CheckFence applies the rule to what FenceFirst returned: the first source transaction the group carries must end above the committed
// position, and the term of the row must not be newer than the applier's own.
func CheckFence(rowLSN LSN, rowTerm, myTerm int64, firstCommitEnd LSN) error {
	if rowTerm > myTerm {
		return fmt.Errorf("%w: a newer leader holds the transfer", ErrFenced)
	}
	if firstCommitEnd <= rowLSN {
		return fmt.Errorf("%w: the transaction was applied already", ErrFenced)
	}
	return nil
}

// FenceLast is the last statement: it moves the position only from the value that was read and only for the applier's own term, and
// zero rows aborts the transaction (the caller checks the tag).
func FenceLast(transferID int64, prev, next LSN, term int64) Stmt {
	return Stmt{SQL: "UPDATE kingres_transfer.progress SET commit_lsn = $1 WHERE transfer_id = $2 AND commit_lsn = $3 AND term = $4",
		Args: []any{next.String(), transferID, prev.String(), term}}
}

// AckPosition is how far the slot may be told that the changes are safe: the progress row of a cluster transaction that committed, never
// the position of what was only received (rule R9). A keepalive moves it only when nothing is waiting to be applied.
func AckPosition(committed, received LSN, queued bool) LSN {
	if queued {
		return committed
	}
	if received > committed {
		return received
	}
	return committed
}

// Col is a column of an applier statement: its name and the type that the text values are cast to.
type Col struct {
	Name string
	Type string
}

var typeRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_ .,()\[\]]{0,127}$`)

func colList(cols []Col) (names, casts, unn []string, err error) {
	if len(cols) == 0 {
		return nil, nil, nil, fmt.Errorf("%w: no columns", ErrPlan)
	}
	for i, c := range cols {
		id, e := sqlx.NewIdent(c.Name)
		if e != nil {
			return nil, nil, nil, e
		}
		// A type is written as the catalog prints it; a quoted name, a semicolon or a comment is not a type. A user type that needs quotes is
		// not carried by the first version.
		if !typeRe.MatchString(c.Type) || strings.Contains(c.Type, "--") {
			return nil, nil, nil, fmt.Errorf("%w: column %d has a type that cannot be written", ErrPlan, i+1)
		}
		names = append(names, id.String())
		casts = append(casts, fmt.Sprintf("u.%s::%s", id, c.Type))
		unn = append(unn, fmt.Sprintf("$%d::text[]", i+1))
	}
	return names, casts, unn, nil
}

func unnestAlias(names []string) string { return strings.Join(names, ", ") }

// InsertBatch is the insert of a run of rows of one table: the values arrive as one text array per column and are cast to the column's
// type, so one statement carries the whole run. A column that is generated is not in cols; an identity ALWAYS column is written with
// OVERRIDING SYSTEM VALUE.
func InsertBatch(schema, table string, cols []Col) (string, error) {
	q, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return "", err
	}
	names, casts, unn, err := colList(cols)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("INSERT INTO %s (%s) OVERRIDING SYSTEM VALUE SELECT %s FROM unnest(%s) AS u(%s)",
		q, strings.Join(names, ", "), strings.Join(casts, ", "), strings.Join(unn, ", "), unnestAlias(names)), nil
}

// UpdateBatch updates a run of rows that change the same columns: set are the changed columns and key the key, both arriving as text
// arrays in this order (the set columns, then the key columns). A column the source did not send (an unchanged TOAST value) is not in
// set.
func UpdateBatch(schema, table string, set, key []Col) (string, error) {
	q, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return "", err
	}
	if len(set) == 0 || len(key) == 0 {
		return "", fmt.Errorf("%w: an update needs columns and a key", ErrPlan)
	}
	all := append(append([]Col(nil), set...), key...)
	names, casts, unn, err := colList(all)
	if err != nil {
		return "", err
	}
	var sets, conds []string
	for i := range set {
		sets = append(sets, fmt.Sprintf("%s = %s", names[i], casts[i]))
	}
	for i := range key {
		k := names[len(set)+i]
		conds = append(conds, fmt.Sprintf("t.%s = %s", k, casts[len(set)+i]))
	}
	return fmt.Sprintf("UPDATE %s AS t SET %s FROM unnest(%s) AS u(%s) WHERE %s", q, strings.Join(sets, ", "), strings.Join(unn, ", "), unnestAlias(names), strings.Join(conds, " AND ")), nil
}

// DeleteBatch deletes a run of rows by key.
func DeleteBatch(schema, table string, key []Col) (string, error) {
	q, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return "", err
	}
	if len(key) == 0 {
		return "", fmt.Errorf("%w: a delete needs a key", ErrPlan)
	}
	names, casts, unn, err := colList(key)
	if err != nil {
		return "", err
	}
	var conds []string
	for i := range key {
		conds = append(conds, fmt.Sprintf("t.%s = %s", names[i], casts[i]))
	}
	return fmt.Sprintf("DELETE FROM %s AS t USING unnest(%s) AS u(%s) WHERE %s", q, strings.Join(unn, ", "), unnestAlias(names), strings.Join(conds, " AND ")), nil
}

// TruncateStatement empties a table through the router.
func TruncateStatement(schema, table string) (string, error) {
	q, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return "", err
	}
	return "TRUNCATE " + q.String(), nil
}
