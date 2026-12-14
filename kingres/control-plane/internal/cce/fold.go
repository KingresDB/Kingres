// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cce

import (
	"fmt"
	"strings"
)

// Source is the name of the column at the source: the name the source's own catalog and log use, which the structure hash is made from.
func (c Column) Source() string {
	if c.SourceName != "" {
		return c.SourceName
	}
	return c.Name
}

// FoldsColumnNames says whether the column names of a kind are folded to lower case on the target: Oracle and Db2 keep an unquoted name in upper case, so a name that is entirely
// upper case was made without quotes and is the lower case name that PostgreSQL would make (owner decision of 2026-12-14, the same rule as for table names). A mixed-case name
// was quoted at the source and stays as it is. The other kinds keep their names as the source gives them.
func FoldsColumnNames(k Kind) bool { return k == KindOracle || k == KindDB2 }

// TargetColumnName is the name that a source column has on the target. nameCase is the mirror's setting: "exact" keeps every name, "lower" (the default) folds as above.
func TargetColumnName(k Kind, nameCase, name string) string {
	if nameCase == "exact" || !FoldsColumnNames(k) || name != strings.ToUpper(name) {
		return name
	}
	return strings.ToLower(name)
}

// ColumnCollision is the refusal of two source columns of one table that get the same name on the target.
type ColumnCollision struct {
	Table   string
	Columns []string // the source names, in order
	Target  string
}

func (e *ColumnCollision) Error() string {
	return fmt.Sprintf("the columns %s of the table %s would all be named %q on the target; rename one at the source (a quoted name that is not upper case does not fold)", `"`+strings.Join(e.Columns, `" and "`)+`"`, e.Table, e.Target)
}

// FoldColumnNames returns the structure with the target names of its columns (Name) and the source names kept (SourceName); the structure itself is not changed. A structure of a
// kind that does not fold, or one that has no name to fold, is returned as it is. Two columns that get one name are a *ColumnCollision.
func FoldColumnNames(k Kind, nameCase string, st *Structure) (*Structure, error) {
	if !FoldsColumnNames(k) || nameCase == "exact" {
		return st, nil
	}
	changed := false
	for _, c := range st.Columns {
		if TargetColumnName(k, nameCase, c.Name) != c.Name {
			changed = true
			break
		}
	}
	out := st
	if changed {
		cp := *st
		cp.Columns = append([]Column(nil), st.Columns...)
		for i := range cp.Columns {
			if n := TargetColumnName(k, nameCase, cp.Columns[i].Name); n != cp.Columns[i].Name {
				cp.Columns[i].SourceName = cp.Columns[i].Name
				cp.Columns[i].Name = n
			}
		}
		out = &cp
	}
	seen := map[string]string{}
	for _, c := range out.Columns {
		if first, ok := seen[c.Name]; ok {
			return out, &ColumnCollision{Table: out.Table.String(), Columns: []string{first, c.Source()}, Target: c.Name}
		}
		seen[c.Name] = c.Source()
	}
	return out, nil
}
