// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

// ALTER TABLE in the static check of planned statements (see assess_sql.go). The rules are check_alter_table in contrib/kingres_shard/src/utility.c and the
// list "DDL on distributed and reference tables" of contrib/kingres_shard/README.md.

import (
	"fmt"
	"strings"
)

func (c *classifier) alterTable(t []sqlTok) stmtResult {
	i := skipWords(t, 2, "if", "exists", "only")
	if i < len(t) && t[i].is("all") {
		return unknown("alter_table_all", "ALTER TABLE ALL IN TABLESPACE changes many tables.")
	}
	k, e, n, ok := c.target(t, i)
	if !ok {
		return c.mentions(t)
	}
	if !e.InScope {
		// a table that is not part of the migration stays an ordinary table: a key from it to a table that will be distributed is refused (check_foreign_keys_to_dist)
		for j := n; j+1 < len(t); j++ {
			if t[j].is("references") {
				parts, _ := c.name(t, j+1)
				if pk, ok := c.key(parts); ok {
					if pe := c.sc.table(pk); pe.InScope && !pe.Reference {
						return inScopeResult(pk, refused("foreign_key_to_distributed", fmt.Sprintf("A foreign key to the table %s, which will be distributed, is possible only from a colocated distributed table; %s stays an ordinary table.", pk, k),
							"Distribute the table that holds the key in the same migration, with the key on the distribution columns, or leave the key out."))
					}
				}
			}
		}
		return notAffected(k)
	}
	if n < len(t) && t[n].isSym("*") {
		n++
	}
	actions := splitActions(t[n:])
	if len(actions) == 0 {
		return inScopeResult(k, unknown("alter_table_empty", "The statement has no action this check can read."))
	}
	var out stmtResult
	for j, a := range actions {
		r := c.alterAction(a, k, e)
		if j == 0 {
			out = r
		} else {
			out = worse(out, r)
		}
	}
	return inScopeResult(k, out)
}

// splitActions splits the actions of ALTER TABLE at the commas outside parentheses.
func splitActions(t []sqlTok) [][]sqlTok {
	var out [][]sqlTok
	depth, start := 0, 0
	for i, x := range t {
		switch {
		case x.isSym("("):
			depth++
		case x.isSym(")"):
			depth--
		case x.isSym(",") && depth == 0:
			out = append(out, t[start:i])
			start = i + 1
		}
	}
	if start < len(t) {
		out = append(out, t[start:])
	}
	var ne [][]sqlTok
	for _, a := range out {
		if len(a) > 0 {
			ne = append(ne, a)
		}
	}
	return ne
}

func notSupportedForm(form string) stmtResult {
	return refused("form_not_supported", fmt.Sprintf("%s is not supported on distributed tables yet.", form),
		"Run the change before the table is distributed, or leave it out. The list of supported statements is in the README of kingres_shard (DDL on distributed and reference tables).")
}

var constraintStarters = map[string]bool{"constraint": true, "primary": true, "unique": true, "check": true, "foreign": true, "exclude": true}

func (c *classifier) alterAction(a []sqlTok, k tableKey, e scopeEntry) stmtResult {
	if len(a) == 0 {
		return unknown("alter_table_empty", "The statement has no action this check can read.")
	}
	switch {
	case a[0].is("add"):
		return c.addAction(a, k, e)
	case a[0].is("drop"):
		i := 1
		if i < len(a) && a[i].is("constraint") {
			return res(verdictSupported, "drop_constraint", "DROP CONSTRAINT is propagated to every node.", "")
		}
		i = skipWords(a, i, "column", "if", "exists")
		if i >= len(a) || !a[i].isName() {
			return unknown("drop_form", "The form of DROP is not covered by the static rules.")
		}
		col := a[i].text
		if !e.Reference && col == e.Column {
			return refused("drop_distribution_column", fmt.Sprintf("The distribution column %q cannot be dropped.", col),
				"Change the distribution column first (kingres-cli table alter), or leave the column in.")
		}
		for _, x := range a[i+1:] {
			if x.is("cascade") {
				return refused("drop_column_cascade", "DROP COLUMN ... CASCADE could drop objects that exist on one node only.", "Drop the dependent objects first, then the column without CASCADE.")
			}
		}
		return res(verdictSupported, "drop_column", "DROP COLUMN is propagated to every node.", "")
	case a[0].is("alter"):
		i := skipWords(a, 1, "column")
		if i >= len(a) || !a[i].isName() {
			return unknown("alter_form", "The form of ALTER is not covered by the static rules.")
		}
		rest := a[i+1:]
		switch {
		case startsWith(rest, "type"), startsWith(rest, "set", "data", "type"):
			return columnTypeVerdict(rest, a[i].text, e)
		case startsWith(rest, "set", "default"), startsWith(rest, "drop", "default"), startsWith(rest, "set", "not", "null"), startsWith(rest, "drop", "not", "null"):
			return res(verdictSupported, "alter_column_default_null", "SET and DROP of a default or NOT NULL are propagated to every node.", "")
		}
		return notSupportedForm("This form of ALTER COLUMN")
	case a[0].is("validate") && len(a) > 1 && a[1].is("constraint"):
		return res(verdictSupported, "validate_constraint", "VALIDATE CONSTRAINT is propagated to every node.", "")
	case startsWith(a, "owner", "to"):
		return res(verdictSupported, "owner_to", "OWNER TO is propagated to every node.", "The role must exist on every node: roles are not synchronized.")
	case a[0].is("rename"):
		i := 1
		switch {
		case i < len(a) && a[i].is("to"):
			if i+1 < len(a) && a[i+1].isName() && len(a[i+1].text)+6 > 63 {
				return refused("name_too_long", "The new name is too long: the bucket partitions are named after the table and need 6 more characters (63 in all).", "Use a name of at most 57 characters.")
			}
			return res(verdictSupported, "rename_table", "RENAME TO is propagated to every node (the bucket partitions are renamed too).", "")
		case i < len(a) && a[i].is("constraint"):
			return refused("rename_constraint", "RENAME CONSTRAINT is not supported on distributed tables.", "Drop the constraint and add it again with the new name, or rename it before the table is distributed.")
		}
		i = skipWords(a, i, "column")
		if i < len(a) && a[i].isName() {
			if !e.Reference && a[i].text == e.Column {
				return refused("rename_distribution_column", fmt.Sprintf("The distribution column %q cannot be renamed.", a[i].text),
					"Leave the column name as it is.")
			}
			return res(verdictSupported, "rename_column", "RENAME COLUMN is propagated to every node.", "")
		}
		return unknown("rename_form", "The form of RENAME is not covered by the static rules.")
	case startsWith(a, "enable", "row", "level", "security"), startsWith(a, "disable", "row", "level", "security"),
		startsWith(a, "force", "row", "level", "security"), startsWith(a, "no", "force", "row", "level", "security"):
		return refused("row_level_security", "Row-level security is not supported on distributed tables yet.",
			"Keep the table out of the migration, or filter in the application or in a view (this weakens access control and needs a manual review).")
	case startsWith(a, "attach", "partition"), startsWith(a, "detach", "partition"):
		return unknown("attach_detach_partition", "ATTACH and DETACH PARTITION are supported only on a user-partitioned distributed table; this check does not know whether the table is one.")
	case startsWith(a, "set", "schema"):
		return notSupportedForm("SET SCHEMA")
	case startsWith(a, "enable"), startsWith(a, "disable"):
		return notSupportedForm("ENABLE and DISABLE of triggers and rules")
	case startsWith(a, "set"), startsWith(a, "reset"):
		return notSupportedForm("Storage parameters and SET")
	}
	return notSupportedForm("This form of ALTER TABLE")
}

// columnTypeVerdict is ALTER COLUMN ... TYPE (check_type_change in utility.c): the distribution column cannot change; a USING expression must be built-in
// immutable, which this check does not read; a conversion to money is refused.
func columnTypeVerdict(rest []sqlTok, col string, e scopeEntry) stmtResult {
	if !e.Reference && col == e.Column {
		return refused("alter_distribution_column_type", fmt.Sprintf("The type of the distribution column %q cannot be changed (the rows would belong to other buckets).", col),
			"Change the type before the table is distributed.")
	}
	if containsWord(rest, "money") {
		return refused("alter_column_type_money", "A conversion to money is refused: it follows lc_monetary of the node.", "Use numeric.")
	}
	if containsWord(rest, "using") {
		return unknown("alter_column_type_using", "ALTER COLUMN ... TYPE with USING is accepted only when the expression uses the columns of the table, constants and built-in immutable functions; this check does not read it.")
	}
	return res(verdictSupported, "alter_column_type", "ALTER COLUMN ... TYPE rewrites the table on every node in one transaction.",
		"The table is locked for the time of the rewrite on every node. A conversion from money, and one through a cast function of a user, are refused.")
}

// addAction is ADD COLUMN or ADD constraint. Every part of a column definition is judged and the worst verdict is the answer.
func (c *classifier) addAction(a []sqlTok, k tableKey, e scopeEntry) stmtResult {
	i := 1
	if i < len(a) && a[i].is("constraint") || i < len(a) && a[i].kind == 'w' && constraintStarters[a[i].text] && !a[i].is("column") {
		return c.addConstraint(a, i, k, e)
	}
	i = skipWords(a, i, "column")
	i = skipWords(a, i, "if", "not", "exists")
	if i >= len(a) || !a[i].isName() {
		return unknown("add_form", "The form of ADD is not covered by the static rules.")
	}
	i++ // the name
	// the type runs to the first constraint keyword
	typ := []string{}
	for i < len(a) && !isColumnConstraintStart(a[i]) {
		typ = append(typ, a[i].text)
		i++
	}
	out := res(verdictSupported, "add_column", "ADD COLUMN with a constant default is propagated to every node.", "")
	for _, w := range typ {
		switch w {
		case "serial", "bigserial", "smallserial", "serial2", "serial4", "serial8":
			out = worse(out, refused("add_column_serial", "ADD COLUMN of a serial type would create a different sequence on every node.",
				"Add the column without a default and fill it, or use a value that comes from the application."))
		}
	}
	for i < len(a) {
		switch {
		case a[i].is("generated"):
			if startsWith(a[i:], "generated", "always", "as", "identity") || startsWith(a[i:], "generated", "by", "default", "as", "identity") || containsWord(a[i:min(i+6, len(a))], "identity") {
				out = worse(out, refused("add_column_identity", "ADD COLUMN with an identity is not supported yet.", "Add the column without an identity and fill it from the application."))
			} else {
				out = worse(out, unknown("add_column_generated", "A generated column is not covered by the static rules."))
			}
		case a[i].is("references"):
			parts, _ := c.name(a, i+1)
			fk := c.foreignKeyVerdict(parts, e)
			// the new column cannot be the distribution column, so a key from it to a distributed table never joins the distribution columns
			if pk, ok := c.key(parts); ok && !e.Reference {
				if pe := c.sc.table(pk); pe.InScope && !pe.Reference {
					fk = refused("foreign_key_not_distribution_column", "A foreign key between distributed tables must contain the distribution column of both tables; the new column is not the distribution column.",
						"Add the column without the key and add a key on the distribution columns afterwards, or leave the key out.")
				}
			}
			out = worse(out, fk)
		case a[i].is("unique"), a[i].is("primary"):
			if !e.Reference {
				out = worse(out, refused("unique_without_distribution_column", fmt.Sprintf("A unique or primary key on the new column does not include the distribution column %q, so each group can enforce it only for its own rows.", e.Column),
					"Add the column first and the key afterwards, with the distribution column in it (this weakens uniqueness and needs a manual review), or keep the table out of the migration."))
			}
		case a[i].is("default"):
			j := i + 1
			end := j
			depth := 0
			if end < len(a) && a[end].is("null") {
				end++ // DEFAULT NULL: the word is the value, not the constraint NULL
			}
			for end < len(a) {
				if a[end].isSym("(") {
					depth++
				} else if a[end].isSym(")") {
					depth--
				} else if depth == 0 && isColumnConstraintStart(a[end]) {
					break
				}
				end++
			}
			if r, bad := defaultVerdict(a[j:end], typ); bad {
				out = worse(out, r)
			}
			i = end
			continue
		}
		i++
	}
	return out
}

func containsWord(t []sqlTok, w string) bool {
	for _, x := range t {
		if x.is(w) {
			return true
		}
	}
	return false
}

func isColumnConstraintStart(t sqlTok) bool {
	if t.kind != 'w' {
		return false
	}
	switch t.text {
	case "constraint", "not", "null", "check", "references", "unique", "primary", "default", "generated", "collate":
		return true
	}
	return false
}

// defaultVerdict says whether the default is a constant the extension accepts: a literal, optionally negative, optionally cast, optionally in
// parentheses. It returns bad = true with the verdict when it is not.
func defaultVerdict(d []sqlTok, typ []string) (stmtResult, bool) {
	for len(d) >= 2 && d[0].isSym("(") && d[len(d)-1].isSym(")") {
		d = d[1 : len(d)-1]
	}
	// cut a cast: literal :: type
	lit := d
	for i, x := range d {
		if x.isSym(":") && i+1 < len(d) && d[i+1].isSym(":") {
			lit = d[:i]
			typ = append(typ, wordsOf(d[i+2:])...)
			break
		}
	}
	for len(lit) >= 2 && lit[0].isSym("(") && lit[len(lit)-1].isSym(")") {
		lit = lit[1 : len(lit)-1]
	}
	// CAST(literal AS type)
	if len(lit) >= 5 && lit[0].is("cast") && lit[1].isSym("(") && lit[len(lit)-1].isSym(")") {
		for i := 2; i < len(lit); i++ {
			if lit[i].is("as") {
				typ = append(typ, wordsOf(lit[i+1:len(lit)-1])...)
				lit = lit[2:i]
				break
			}
		}
	}
	if len(lit) >= 2 && (lit[0].isSym("-") || lit[0].isSym("+")) {
		lit = lit[1:]
	}
	if len(lit) == 1 && (lit[0].kind == 'n' || lit[0].kind == 's' || lit[0].is("true") || lit[0].is("false") || lit[0].is("null")) {
		if lit[0].kind == 's' && !safeTextDefaultType(typ) {
			return unknown("add_column_default_text", "A default written as a string is judged by the type of the column: for a date, time, object-name, domain, range or array type the extension may refuse it, and this check does not read the text."), true
		}
		return stmtResult{}, false
	}
	// refused only for what is certainly not a constant: a function call or a clock word; any other form (.5, 0x1F, ...) is left to a rehearsal
	for i, x := range d {
		clock := x.is("current_timestamp") || x.is("current_date") || x.is("current_time") || x.is("localtimestamp") || x.is("localtime") || x.is("current_user") || x.is("session_user")
		call := x.kind == 'w' && i+1 < len(d) && d[i+1].isSym("(") && !x.is("cast")
		if clock || call {
			return refused("add_column_default_not_constant", "ADD COLUMN with a default that is not a constant would give different values on different nodes.",
				"Add the column without a default and UPDATE it, or use a constant default."), true
		}
	}
	return unknown("add_column_default_form", "The form of this default is not covered by the static rules; the extension accepts only a constant (a literal, optionally cast)."), true
}

func wordsOf(t []sqlTok) []string {
	var out []string
	for _, x := range t {
		out = append(out, x.text)
	}
	return out
}

// safeTextDefaultType: the built-in types for which a string default is a constant on every node (a domain, a range, an array or a type this check does not
// know is left to a rehearsal).
func safeTextDefaultType(typ []string) bool {
	if len(typ) == 0 {
		return false
	}
	for _, w := range typ {
		switch strings.ToLower(w) {
		case "text", "varchar", "char", "character", "varying", "bpchar", "integer", "int", "int2", "int4", "int8", "smallint", "bigint", "numeric", "decimal",
			"real", "float4", "float8", "double", "precision", "boolean", "bool", "bytea", "uuid", "(", ")", ",":
		default:
			if n := strings.Trim(w, "0123456789"); n != "" || w == "" {
				return false
			}
		}
	}
	return true
}

// foreignKeyVerdict: a key from a distributed table. To a reference table of the migration it is propagated; to a table that exists and is not part of
// the migration it is refused; anything else needs the rules of colocation and is left to a rehearsal.
func (c *classifier) foreignKeyVerdict(parts []string, child scopeEntry) stmtResult {
	pk, ok := c.key(parts)
	if !ok {
		return unknown("foreign_key", "The target of the foreign key is not readable by the static rules.")
	}
	pe := c.sc.table(pk)
	switch {
	case pe.InScope && pe.Reference:
		return res(verdictSupported, "foreign_key_to_reference", "A foreign key to a reference table is propagated to every node.", "")
	case !pe.InScope && pe.Exists:
		return refused("foreign_key_to_plain_table", fmt.Sprintf("A foreign key from a distributed table to the table %s, which is not distributed, is refused.", pk),
			"Make the table a reference table or distribute it with the same colocation, or leave the key out.")
	}
	return unknown("foreign_key_colocation", "A foreign key between distributed tables must be on the distribution columns of colocated tables; this check does not read the key.")
}

func (c *classifier) addConstraint(a []sqlTok, i int, k tableKey, e scopeEntry) stmtResult {
	if a[i].is("constraint") {
		i += 2 // the word and the name
	}
	if i >= len(a) {
		return unknown("add_constraint", "The constraint is not covered by the static rules.")
	}
	switch {
	case a[i].is("check"):
		return res(verdictSupported, "add_check", "ADD CONSTRAINT CHECK is propagated to every node.", "")
	case a[i].is("exclude"):
		return refused("exclusion_constraint", "Exclusion constraints are not supported.", "Leave the constraint out, or enforce it in the application.")
	case a[i].is("primary"), a[i].is("unique"):
		for j := i; j+1 < len(a); j++ {
			if a[j].is("using") && a[j+1].is("index") {
				return refused("constraint_using_index", "A constraint built on an existing index (USING INDEX) is not supported yet.", "Add the constraint with its column list.")
			}
		}
		if e.Reference {
			return res(verdictSupported, "add_unique", "A unique key on a reference table is propagated to every node.", "")
		}
		cols, _ := firstColumnList(a, i)
		if containsStr(cols, e.Column) {
			return res(verdictSupported, "add_unique", "A unique or primary key that includes the distribution column is propagated to every node.", "")
		}
		return refused("unique_without_distribution_column", fmt.Sprintf("The key does not include the distribution column %q, so each group can enforce it only for its own rows.", e.Column),
			"Add the distribution column to the key (this weakens uniqueness: the key is then unique per value of that column and needs a manual review), or keep the table out of the migration.")
	case a[i].is("foreign"):
		for j := i; j < len(a); j++ {
			if a[j].is("references") {
				parts, _ := c.name(a, j+1)
				return c.foreignKeyVerdict(parts, e)
			}
		}
	}
	return unknown("add_constraint", "The constraint is not covered by the static rules.")
}
