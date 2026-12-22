// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

// The static check of planned statements of the migration assessment (issue 115, ADR 0087, design migration-assessment-issue115.md, section 2.7).
//
// No PostgreSQL parser is called and nothing is run: a small tokenizer skips comments and quoted text, finds the table a statement names and the form
// of the action, and applies the rules of "DDL on distributed and reference tables" in contrib/kingres_shard/README.md (the code is
// contrib/kingres_shard/src/utility.c). The rules are for a cluster with more than one shard group; with one group every statement runs locally.
// A form the rules cannot decide is "unknown" (it needs a rehearsal), never "supported".

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// Verdicts of a planned statement.
const (
	verdictSupported   = "supported"
	verdictLocal       = "local"
	verdictRefused     = "refused"
	verdictUnknown     = "unknown"
	verdictNotAffected = "notAffected"
	verdictNotDDL      = "notDdl"
)

// sqlTok is a token of a statement: kind w (word, folded to lower case), q (quoted identifier), n (number), s (string or dollar-quoted text), o (one symbol).
type sqlTok struct {
	kind byte
	text string // w: lower case; q: the name as written inside the quotes; n, s, o: as written
}

func (t sqlTok) isName() bool        { return t.kind == 'w' || t.kind == 'q' }
func (t sqlTok) is(w string) bool    { return t.kind == 'w' && t.text == w }
func (t sqlTok) isSym(c string) bool { return t.kind == 'o' && t.text == c }
func isWordStart(r rune) bool        { return r == '_' || unicode.IsLetter(r) }
func isWordPart(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// tokenizeSQL splits a statement text. It never fails: an unterminated string or comment ends at the end of the text.
func tokenizeSQL(s string) []sqlTok {
	var out []sqlTok
	r := []rune(s)
	esc := false // the next string is an E'...' string: a backslash escapes the next character
	for i := 0; i < len(r); {
		c := r[i]
		switch {
		case unicode.IsSpace(c):
			i++
		case c == '-' && i+1 < len(r) && r[i+1] == '-':
			for i < len(r) && r[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(r) && r[i+1] == '*':
			depth := 1
			i += 2
			for i < len(r) && depth > 0 {
				switch {
				case r[i] == '/' && i+1 < len(r) && r[i+1] == '*':
					depth++
					i += 2
				case r[i] == '*' && i+1 < len(r) && r[i+1] == '/':
					depth--
					i += 2
				default:
					i++
				}
			}
		case c == '\'':
			j := i + 1
			for j < len(r) {
				if esc && r[j] == '\\' {
					j += 2
					continue
				}
				if r[j] == '\'' {
					if j+1 < len(r) && r[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			out = append(out, sqlTok{kind: 's', text: string(r[i:min(j+1, len(r))])})
			i = min(j+1, len(r))
			esc = false
		case c == '"':
			var b strings.Builder
			j := i + 1
			for j < len(r) {
				if r[j] == '"' {
					if j+1 < len(r) && r[j+1] == '"' {
						b.WriteRune('"')
						j += 2
						continue
					}
					break
				}
				b.WriteRune(r[j])
				j++
			}
			out = append(out, sqlTok{kind: 'q', text: b.String()})
			i = j + 1
		case c == '$':
			// a dollar-quoted text $tag$ ... $tag$, or a parameter $1
			j := i + 1
			for j < len(r) && isWordPart(r[j]) && r[j] != '$' {
				j++
			}
			if j < len(r) && r[j] == '$' && (j == i+1 || !unicode.IsDigit(r[i+1])) {
				end := indexRunes(r, j+1, r[i:j+1])
				if end < 0 {
					out = append(out, sqlTok{kind: 's', text: string(r[i:])})
					i = len(r)
				} else {
					out = append(out, sqlTok{kind: 's', text: string(r[i : end+(j+1-i)])})
					i = end + (j + 1 - i)
				}
				break
			}
			out = append(out, sqlTok{kind: 'n', text: string(r[i:j])})
			i = j
		case unicode.IsDigit(c):
			j := i
			for j < len(r) && (unicode.IsDigit(r[j]) || r[j] == '.' || r[j] == '_' || ((r[j] == 'e' || r[j] == 'E') && j+1 < len(r) && (unicode.IsDigit(r[j+1]) || r[j+1] == '-' || r[j+1] == '+'))) {
				if (r[j] == 'e' || r[j] == 'E') && j+1 < len(r) && (r[j+1] == '-' || r[j+1] == '+') {
					j++
				}
				j++
			}
			out = append(out, sqlTok{kind: 'n', text: string(r[i:j])})
			i = j
		case isWordStart(c):
			j := i
			for j < len(r) && isWordPart(r[j]) {
				j++
			}
			w := string(r[i:j])
			// E'...' and B'...' prefixes are part of the string
			if j < len(r) && r[j] == '\'' && len(w) == 1 && strings.ContainsAny(w, "eEbBxXnNuU") {
				esc = w == "e" || w == "E"
				i = j
				continue
			}
			// U&"..." and U&'...' hold escapes that this tokenizer does not decode: the statement is marked
			if (w == "u" || w == "U") && j+1 < len(r) && r[j] == '&' && (r[j+1] == '"' || r[j+1] == '\'') {
				out = append(out, sqlTok{kind: 'x', text: "U&"})
				i = j + 1
				continue
			}
			out = append(out, sqlTok{kind: 'w', text: strings.ToLower(w)})
			i = j
		default:
			out = append(out, sqlTok{kind: 'o', text: string(c)})
			i++
		}
	}
	return out
}

// splitStatements splits tokens at the semicolons and drops the empty parts.
func splitStatements(toks []sqlTok) [][]sqlTok {
	var out [][]sqlTok
	var cur []sqlTok
	for _, t := range toks {
		if t.isSym(";") {
			if len(cur) > 0 {
				out = append(out, cur)
			}
			cur = nil
			continue
		}
		cur = append(cur, t)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// scopeEntry is what the check knows of a table a statement names.
type scopeEntry struct {
	Exists    bool
	InScope   bool // proposed for distribution, or distributed already
	Reference bool
	Column    string // the distribution column (hash)
	// PartitionOf is set when the relation is a bucket partition or a user partition of a table in scope.
	PartitionOf *tableKey
}

// stmtScope answers the questions of the classifier; the first pass records the names, the second pass answers them.
type stmtScope interface {
	table(k tableKey) scopeEntry
	// index resolves the name of an index to the table it belongs to.
	index(k tableKey) (tableKey, bool)
	// ambiguous lists the other schemas that hold a table in scope with this name, for a name written without a schema.
	ambiguous(table, defSchema string) []string
	// created records that an earlier statement of the request makes the index on the table.
	created(index, table tableKey)
}

// stmtResult is the verdict of one statement text.
type stmtResult struct {
	Verdict string
	Code    string
	Message string
	Next    string
	Table   *tableKey
	inScope bool
}

var verdictRank = map[string]int{verdictNotDDL: 0, verdictNotAffected: 1, verdictLocal: 2, verdictSupported: 3, verdictUnknown: 4, verdictRefused: 5}

func worse(a, b stmtResult) stmtResult {
	if verdictRank[b.Verdict] > verdictRank[a.Verdict] {
		return b
	}
	return a
}

func res(verdict, code, msg, next string) stmtResult {
	return stmtResult{Verdict: verdict, Code: code, Message: msg, Next: next}
}

func refused(code, msg, next string) stmtResult { return res(verdictRefused, code, msg, next) }
func unknown(code, msg string) stmtResult {
	return res(verdictUnknown, code, msg, "Rehearse the statement on a clone of the database (kingres-cli snapshot clone) or a test cluster before the migration.")
}

// classifier holds the pass state.
type classifier struct {
	defSchema string
	sc        stmtScope
	ambig     []string // set while a statement names a table without a schema that exists in scope in another schema
}

// classifyStatementText gives the verdict of one text from the request. A text with several statements is refused when it names a table of the
// migration (the extension refuses a query string with several statements for such a table).
func classifyStatementText(sqlText, defSchema string, sc stmtScope) stmtResult {
	c := &classifier{defSchema: defSchema, sc: sc}
	parts := splitStatements(tokenizeSQL(sqlText))
	if len(parts) == 0 {
		return res(verdictNotDDL, "empty_statement", "The text holds no statement.", "")
	}
	var out stmtResult
	any := false
	for i, p := range parts {
		r := c.one(p)
		if r.inScope {
			any = true
		}
		if i == 0 {
			out = r
		} else {
			out = worse(out, r)
		}
	}
	if len(parts) > 1 && any {
		return refused("several_statements", "A query string with several statements is refused by the sharding extension when it names a distributed table.",
			"Send one statement per request (one migration step each).")
	}
	return out
}

// name reads a possibly qualified name at i; it returns the key (a 3-part name drops the database), the column part when there is one more part
// than a table needs (set want to 3 to read schema.table.column), and the index after the name.
func (c *classifier) name(t []sqlTok, i int) (parts []string, next int) {
	for i < len(t) && t[i].isName() {
		parts = append(parts, t[i].text)
		i++
		if i+1 < len(t) && t[i].isSym(".") && t[i+1].isName() {
			i++
			continue
		}
		break
	}
	return parts, i
}

func (c *classifier) key(parts []string) (tableKey, bool) {
	switch len(parts) {
	case 1:
		if o := c.sc.ambiguous(parts[0], c.defSchema); len(o) > 0 {
			c.ambig = o
		}
		return tableKey{c.defSchema, parts[0]}, true
	case 2:
		return tableKey{parts[0], parts[1]}, true
	case 3:
		return tableKey{parts[1], parts[2]}, true
	}
	return tableKey{}, false
}

// target reads the table name at i and looks it up.
func (c *classifier) target(t []sqlTok, i int) (k tableKey, e scopeEntry, next int, ok bool) {
	parts, n := c.name(t, i)
	k, ok = c.key(parts)
	if !ok {
		return k, e, i, false
	}
	return k, c.sc.table(k), n, true
}

func skipWords(t []sqlTok, i int, ws ...string) int {
	for i < len(t) {
		hit := false
		for _, w := range ws {
			if t[i].is(w) {
				hit = true
			}
		}
		if !hit {
			return i
		}
		i++
	}
	return i
}

// words reports whether t starts with the words w1, w2, ...
func startsWith(t []sqlTok, ws ...string) bool {
	if len(t) < len(ws) {
		return false
	}
	for i, w := range ws {
		if !t[i].is(w) {
			return false
		}
	}
	return true
}

// one judges one statement and applies the rules that hold for every kind: a name that cannot be read, an ambiguous name, a partition of a table in scope.
func (c *classifier) one(t []sqlTok) stmtResult {
	c.ambig = nil
	for _, x := range t {
		if x.kind == 'x' {
			return unknown("unicode_escape", "The statement holds a U& string or name, which this check does not decode.")
		}
	}
	r := c.judge(t)
	if r.Table != nil && r.Verdict == verdictSupported {
		if e := c.sc.table(*r.Table); e.PartitionOf != nil {
			if bucketPartitionName.MatchString(r.Table.Table) {
				return inScopeResult(*r.Table, refused("bucket_partition", fmt.Sprintf("%s is a bucket partition of %s, not a table of the user: it cannot be renamed, dropped, indexed or altered.", r.Table, e.PartitionOf), "Change the table it belongs to."))
			}
			return inScopeResult(*r.Table, unknown("user_partition", fmt.Sprintf("%s is a partition of the distributed table %s; the partition operations of the table (kingres-cli table partition ...) are the supported way.", r.Table, e.PartitionOf)))
		}
	}
	if len(c.ambig) > 0 && (r.Verdict == verdictNotAffected || r.Verdict == verdictSupported || r.Verdict == verdictLocal) {
		return unknown("ambiguous_table_name", fmt.Sprintf("A table written without a schema is read in %q, and a table of that name is part of the migration in %s. Write the schema, or set defaultSchema.", c.defSchema, strings.Join(c.ambig, ", ")))
	}
	return r
}

var bucketPartitionName = regexp.MustCompile("_b[0-9]{4}$")

func (c *classifier) judge(t []sqlTok) stmtResult {
	switch {
	case startsWith(t, "alter", "table"):
		return c.alterTable(t)
	case startsWith(t, "create", "index"), startsWith(t, "create", "unique", "index"):
		return c.createIndex(t)
	case startsWith(t, "drop", "index"):
		return c.dropIndex(t)
	case startsWith(t, "alter", "index"):
		return c.alterIndex(t)
	case startsWith(t, "drop", "schema"), startsWith(t, "alter", "schema"):
		return c.schemaStmt(t)
	case startsWith(t, "drop", "table"):
		return c.dropTable(t)
	case startsWith(t, "truncate"):
		return c.truncate(t)
	case startsWith(t, "grant"), startsWith(t, "revoke"):
		return c.grant(t)
	case startsWith(t, "comment", "on"):
		return c.comment(t)
	case startsWith(t, "vacuum"), startsWith(t, "analyze"), startsWith(t, "analyse"), startsWith(t, "reindex"), startsWith(t, "lock"), startsWith(t, "explain"):
		return c.localStmt(t)
	case startsWith(t, "cluster"):
		return c.onFirstTable(t, 1, "cluster", "CLUSTER is not supported on distributed tables yet.", "Run it on every node by hand with kingres_shard.enable_routing = off, or leave it out.")
	case startsWith(t, "create", "trigger"), startsWith(t, "create", "constraint", "trigger"), startsWith(t, "create", "or", "replace", "trigger"):
		return c.afterWord(t, "on", "trigger", "Triggers are not supported on distributed tables yet.", "Move the logic to the application or to a trigger on a table that is not distributed.")
	case startsWith(t, "create", "rule"), startsWith(t, "create", "or", "replace", "rule"):
		return c.afterWord(t, "to", "rule", "Rules are not supported on distributed tables yet.", "Use a view or the application.")
	case startsWith(t, "create", "policy"), startsWith(t, "alter", "policy"), startsWith(t, "drop", "policy"):
		return c.afterWord(t, "on", "row_level_security", "Row-level security and policies are not supported on distributed tables yet.", "Keep the table out of the migration, or filter in the application or in a view (this weakens access control and needs a manual review).")
	case startsWith(t, "create", "statistics"):
		return c.afterWord(t, "from", "statistics_object", "Extended statistics are not supported on distributed tables yet.", "Leave the statistics object out.")
	case startsWith(t, "copy"):
		return c.copyStmt(t)
	case startsWith(t, "create", "table"), startsWith(t, "create", "unlogged", "table"), startsWith(t, "create", "temp", "table"), startsWith(t, "create", "temporary", "table"):
		return c.createTable(t)
	case startsWith(t, "do"):
		return unknown("dynamic_sql", "A DO block runs statements that this check cannot see.")
	case t[0].is("select"), t[0].is("insert"), t[0].is("update"), t[0].is("delete"), t[0].is("with"), t[0].is("merge"), t[0].is("values"),
		t[0].is("begin"), t[0].is("start"), t[0].is("commit"), t[0].is("end"), t[0].is("rollback"), t[0].is("savepoint"), t[0].is("release"),
		t[0].is("set"), t[0].is("show"), t[0].is("reset"), t[0].is("call"), t[0].is("execute"), t[0].is("prepare"), t[0].is("deallocate"), t[0].is("discard"):
		return res(verdictNotDDL, "not_ddl", "Not a change of the schema; statements that read or write rows are not checked here.", "")
	}
	return c.mentions(t)
}

// mentions is the answer for a statement that is not recognised: unknown when it names a table of the migration, not affected otherwise.
func (c *classifier) mentions(t []sqlTok) stmtResult {
	r := res(verdictNotAffected, "no_table_of_the_migration", "The statement names no table of the migration.", "")
	for i := 0; i < len(t); i++ {
		if !t[i].isName() {
			continue
		}
		parts, n := c.name(t, i)
		i = n - 1
		if k, ok := c.key(parts); ok {
			if e := c.sc.table(k); e.InScope {
				kk := k
				return stmtResult{Verdict: verdictUnknown, Code: "statement_not_recognised", Table: &kk, inScope: true,
					Message: "The statement names a table of the migration and its form is not covered by the static rules.",
					Next:    "Rehearse the statement on a clone of the database (kingres-cli snapshot clone) or a test cluster before the migration."}
			}
		}
	}
	return r
}

func inScopeResult(k tableKey, r stmtResult) stmtResult {
	r.Table = &k
	r.inScope = true
	return r
}

func notAffected(k tableKey) stmtResult {
	return stmtResult{Verdict: verdictNotAffected, Code: "table_not_in_the_migration", Table: &k,
		Message: fmt.Sprintf("Table %s is not distributed and is not proposed for distribution.", k)}
}

// onFirstTable handles a statement whose table is the name at index i and that a distributed table refuses.
func (c *classifier) onFirstTable(t []sqlTok, i int, code, msg, next string) stmtResult {
	i = skipWords(t, i, "verbose", "table", "only", "if", "exists")
	k, e, _, ok := c.target(t, i)
	if !ok {
		return c.mentions(t)
	}
	if !e.InScope {
		return notAffected(k)
	}
	return inScopeResult(k, refused(code, msg, next))
}

// afterWord handles CREATE TRIGGER ... ON t, CREATE RULE ... TO t, CREATE POLICY ... ON t: the table follows the first such word.
func (c *classifier) afterWord(t []sqlTok, word, code, msg, next string) stmtResult {
	for i := 2; i < len(t); i++ {
		if t[i].is(word) {
			j := skipWords(t, i+1, "only")
			if k, e, _, ok := c.target(t, j); ok {
				if !e.InScope {
					return notAffected(k)
				}
				return inScopeResult(k, refused(code, msg, next))
			}
			break
		}
	}
	return c.mentions(t)
}

func (c *classifier) localStmt(t []sqlTok) stmtResult {
	if t[0].is("explain") {
		// EXPLAIN runs the planner of the statement after it; a statement on a distributed table is planned as usual
		return res(verdictLocal, "explain", "EXPLAIN acts on the node that runs it.", "")
	}
	var first *tableKey
	for i := 1; i < len(t); i++ {
		if !t[i].isName() {
			continue
		}
		switch t[i].text {
		case "verbose", "full", "freeze", "analyze", "analyse", "skip_locked", "table", "only", "index", "concurrently", "in", "share", "exclusive", "mode", "access", "row", "update", "nowait", "system", "schema", "database", "tablespace":
			continue
		}
		parts, n := c.name(t, i)
		if k, ok := c.key(parts); ok {
			e := c.sc.table(k)
			if e.InScope {
				kk := k
				return inScopeResult(kk, res(verdictLocal, "local_statement", "The statement acts on the node that runs it, not on the whole table.", "Run it on every node that holds the table when it matters (maintenance of every shard group)."))
			}
			if first == nil {
				first = &k
			}
		}
		i = n - 1
	}
	if first != nil {
		return notAffected(*first)
	}
	return res(verdictNotAffected, "no_table_of_the_migration", "The statement names no table of the migration.", "")
}

func (c *classifier) copyStmt(t []sqlTok) stmtResult {
	i := 1
	if i < len(t) && t[i].isSym("(") {
		return res(verdictNotDDL, "not_ddl", "COPY of a query is not a change of the schema.", "")
	}
	k, e, n, ok := c.target(t, i)
	if !ok {
		return c.mentions(t)
	}
	if !e.InScope {
		return notAffected(k)
	}
	from := false
	for j := n; j < len(t); j++ {
		if t[j].is("from") {
			from = true
			break
		}
		if t[j].is("to") {
			break
		}
	}
	switch {
	case from && e.Reference:
		return inScopeResult(k, refused("copy_into_reference_table", "COPY ... FROM into a reference table is refused on a cluster with several groups.", "Use INSERT ... SELECT or a multi-row INSERT."))
	case from:
		return res(verdictNotDDL, "not_ddl", "COPY ... FROM into a distributed table is routed by the row router; it does not change the schema.", "")
	}
	return res(verdictNotDDL, "not_ddl", "COPY ... TO reads the table.", "")
}

func (c *classifier) createTable(t []sqlTok) stmtResult {
	sawReference := false
	// a new table that points at a distributed table with a foreign key, inherits from one or is its partition
	for i := 0; i+1 < len(t); i++ {
		switch {
		case t[i].is("references"):
			parts, _ := c.name(t, i+1)
			if k, ok := c.key(parts); ok {
				if e := c.sc.table(k); e.InScope && e.Reference {
					sawReference = true
				} else if e.InScope {
					return inScopeResult(k, refused("foreign_key_to_distributed", "A foreign key from a table that is not distributed to a distributed table is refused.",
						"Distribute the new table too, in the same migration, with a key that includes its distribution column, or leave the key out."))
				}
			}
		case t[i].is("inherits"), t[i].is("partition") && t[i+1].is("of"):
			j := i + 1
			if t[i].is("partition") {
				j = i + 2
			}
			for j < len(t) {
				j = skipWords(t, j, "only")
				if j < len(t) && t[j].isSym("(") {
					j++
				}
				k, e, n, ok := c.target(t, j)
				if !ok {
					break
				}
				if e.InScope {
					return inScopeResult(k, refused("partition_of_distributed", "A new partition or a child table of a distributed table is never created by the user.",
						"Use the partition operations of the table (kingres-cli table partition create)."))
				}
				j = n
				if j < len(t) && t[j].isSym(",") {
					j++
					continue
				}
				break
			}
		}
	}
	if sawReference {
		return res(verdictNotAffected, "new_table_keys_to_reference_table", "A new ordinary table may have a key to a reference table; the table is not part of the migration.", "")
	}
	return c.mentions(t)
}

func (c *classifier) createIndex(t []sqlTok) stmtResult {
	i := 2
	unique := false
	if t[1].is("unique") {
		unique, i = true, 3
	}
	conc := false
	if i < len(t) && t[i].is("concurrently") {
		conc = true
		i++
	}
	i = skipWords(t, i, "if", "not", "exists")
	var idxParts []string
	if i < len(t) && !t[i].is("on") {
		idxParts, _ = c.name(t, i)
	}
	for i < len(t) && !t[i].is("on") {
		i++
	}
	i = skipWords(t, i+1, "only")
	k, e, n, ok := c.target(t, i)
	if !ok {
		return c.mentions(t)
	}
	if !e.InScope {
		return notAffected(k)
	}
	if conc {
		return inScopeResult(k, refused("create_index_concurrently", "CREATE INDEX CONCURRENTLY cannot run in the distributed transaction.",
			"Use CREATE INDEX without CONCURRENTLY (it locks writes on the table while it builds), or build the index before the table is distributed."))
	}
	if unique && !e.Reference {
		cols, listed := firstColumnList(t, n)
		if !listed {
			return inScopeResult(k, unknown("unique_index_unreadable", "The column list of the unique index could not be read, so this check cannot tell whether it includes the distribution column."))
		}
		if !containsStr(cols, e.Column) {
			return inScopeResult(k, refused("unique_without_distribution_column", fmt.Sprintf("The unique index does not include the distribution column %q, so each group can enforce it only for its own rows and PostgreSQL refuses a unique index on the partitioned table that lacks it.", e.Column),
				"Add the distribution column to the index (this weakens uniqueness: it is then unique per value of that column and needs a manual review), or keep the table out of the migration."))
		}
	}
	if len(idxParts) > 0 {
		if ik, ok := c.key(idxParts); ok {
			c.sc.created(ik, k)
		}
	}
	return inScopeResult(k, res(verdictSupported, "create_index", "CREATE INDEX is propagated to every node.", ""))
}

func (c *classifier) dropIndex(t []sqlTok) stmtResult {
	i := 2
	conc := false
	if i < len(t) && t[i].is("concurrently") {
		conc = true
		i++
	}
	i = skipWords(t, i, "if", "exists")
	var tabs []tableKey
	var in []bool
	for i < len(t) {
		parts, n := c.name(t, i)
		if len(parts) == 0 {
			break
		}
		scoped := false
		var tk tableKey
		if ik, ok := c.key(parts); ok {
			if owner, found := c.sc.index(ik); found && c.sc.table(owner).InScope {
				scoped, tk = true, owner
			}
		}
		tabs, in = append(tabs, tk), append(in, scoped)
		i = n
		if i < len(t) && t[i].isSym(",") {
			i++
			continue
		}
		break
	}
	n := 0
	var first tableKey
	for j, b := range in {
		if b {
			if n == 0 {
				first = tabs[j]
			}
			n++
		}
	}
	switch {
	case n == 0:
		return res(verdictNotAffected, "no_table_of_the_migration", "The statement names no index of a table of the migration.", "")
	case n < len(in):
		return inScopeResult(first, refused("mixed_tables", "A DROP INDEX that names indexes of distributed tables and other indexes is refused.", "Use one statement for the indexes of distributed tables."))
	case conc:
		return inScopeResult(first, refused("drop_index_concurrently", "DROP INDEX CONCURRENTLY is not supported on distributed tables.", "Use DROP INDEX without CONCURRENTLY."))
	}
	return inScopeResult(first, res(verdictSupported, "drop_index", "DROP INDEX is propagated to every node.", ""))
}

func (c *classifier) alterIndex(t []sqlTok) stmtResult {
	i := skipWords(t, 2, "if", "exists")
	parts, _ := c.name(t, i)
	if ik, ok := c.key(parts); ok {
		if tk, found := c.sc.index(ik); found && c.sc.table(tk).InScope {
			return inScopeResult(tk, refused("alter_index", "ALTER INDEX is not supported on distributed tables yet.", "Drop and create the index again."))
		}
	}
	return res(verdictNotAffected, "no_table_of_the_migration", "The statement names no table of the migration.", "")
}

// tableList reads comma-separated table names from i.
func (c *classifier) tableList(t []sqlTok, i int) (ks []tableKey, es []scopeEntry, next int) {
	for i < len(t) {
		i = skipWords(t, i, "only")
		k, e, n, ok := c.target(t, i)
		if !ok {
			break
		}
		ks, es = append(ks, k), append(es, e)
		i = n
		if i < len(t) && t[i].isSym("*") {
			i++
		}
		if i < len(t) && t[i].isSym(",") {
			i++
			continue
		}
		break
	}
	return ks, es, i
}

func (c *classifier) multi(ks []tableKey, es []scopeEntry, one stmtResult, what string) stmtResult {
	n := 0
	for _, e := range es {
		if e.InScope {
			n++
		}
	}
	switch {
	case len(ks) == 0:
		return c.mentions(nil)
	case n == 0:
		return notAffected(ks[0])
	case len(ks) > 1 && n < len(ks):
		return inScopeResult(ks[0], refused("mixed_tables", what+" that mixes distributed and other tables is refused.", "Use one statement per table."))
	case len(ks) > 1:
		return inScopeResult(ks[0], unknown("several_distributed_tables", what+" of several distributed tables at once."))
	}
	return inScopeResult(ks[0], one)
}

func (c *classifier) dropTable(t []sqlTok) stmtResult {
	i := skipWords(t, 2, "if", "exists")
	ks, es, n := c.tableList(t, i)
	cascade := false
	for _, x := range t[n:] {
		if x.is("cascade") {
			cascade = true
		}
	}
	one := res(verdictSupported, "drop_table", "DROP TABLE is propagated to every node.", "")
	if cascade {
		one = unknown("drop_cascade", "DROP TABLE ... CASCADE drops dependent objects; the event trigger stops cascades that reach objects on one node only.")
	}
	return c.multi(ks, es, one, "DROP TABLE")
}

func (c *classifier) truncate(t []sqlTok) stmtResult {
	ks, es, n := c.tableList(t, skipWords(t, 1, "table"))
	one := res(verdictSupported, "truncate", "TRUNCATE is propagated to every node.", "")
	for _, x := range t[n:] {
		if x.is("cascade") {
			one = unknown("truncate_cascade", "TRUNCATE ... CASCADE reaches the tables that refer to the table.")
		}
	}
	return c.multi(ks, es, one, "TRUNCATE")
}

func (c *classifier) grant(t []sqlTok) stmtResult {
	on := -1
	for i, x := range t {
		if x.is("on") {
			on = i
			break
		}
	}
	if on < 0 {
		return res(verdictNotAffected, "no_table_of_the_migration", "The statement names no table of the migration.", "")
	}
	i := on + 1
	if startsWith(t[i:], "all", "tables", "in", "schema") {
		parts, _ := c.name(t, i+4)
		if len(parts) == 1 {
			// the scope answers for "any table of the schema" with the name "*"
			if c.sc.table(tableKey{parts[0], "*"}).InScope {
				return res(verdictRefused, "grant_all_tables_in_schema", "GRANT ... ON ALL TABLES IN SCHEMA reaches a distributed table and is refused.", "Name the tables.")
			}
		}
		return res(verdictNotAffected, "no_table_of_the_migration", "The statement names no table of the migration.", "")
	}
	if i < len(t) && !t[i].is("table") {
		for _, w := range []string{"sequence", "function", "procedure", "routine", "schema", "database", "domain", "type", "language", "tablespace", "foreign", "large", "all", "parameter"} {
			if t[i].is(w) {
				return res(verdictNotAffected, "no_table_of_the_migration", "The statement names no table of the migration.", "")
			}
		}
	}
	i = skipWords(t, i, "table")
	ks, es, _ := c.tableList(t, i)
	one := res(verdictSupported, "grant_revoke", "GRANT and REVOKE on a named table are propagated to every node.",
		"The role must exist on every node: roles are not synchronized.")
	return c.multi(ks, es, one, "GRANT")
}

func (c *classifier) comment(t []sqlTok) stmtResult {
	i := 2
	switch {
	case t[i].is("table"):
		i++
	case t[i].is("index"):
		parts, _ := c.name(t, i+1)
		if ik, ok := c.key(parts); ok {
			if owner, found := c.sc.index(ik); found && c.sc.table(owner).InScope {
				return inScopeResult(owner, unknown("comment_on_index", "A comment on an index of a distributed table is not propagated: it is set on one node only."))
			}
		}
		return res(verdictNotAffected, "no_table_of_the_migration", "The statement names no index of a table of the migration.", "")
	case t[i].is("constraint"):
		for j := i + 1; j+1 < len(t); j++ {
			if t[j].is("on") {
				if k, e, _, ok := c.target(t, skipWords(t, j+1, "domain")); ok && e.InScope {
					return inScopeResult(k, unknown("comment_on_constraint", "A comment on a constraint of a distributed table is not propagated: it is set on one node only."))
				}
				break
			}
		}
		return c.mentions(t)
	case t[i].is("column"):
		parts, _ := c.name(t, i+1)
		if len(parts) >= 2 {
			parts = parts[:len(parts)-1]
		}
		if k, ok := c.key(parts); ok {
			e := c.sc.table(k)
			if !e.InScope {
				return notAffected(k)
			}
			return inScopeResult(k, res(verdictSupported, "comment", "COMMENT on a table or a column is propagated to every node.", ""))
		}
		return c.mentions(t)
	default:
		return c.mentions(t)
	}
	k, e, _, ok := c.target(t, i)
	if !ok {
		return c.mentions(t)
	}
	if !e.InScope {
		return notAffected(k)
	}
	return inScopeResult(k, res(verdictSupported, "comment", "COMMENT on a table or a column is propagated to every node.", ""))
}

// schemaStmt: DROP SCHEMA and ALTER SCHEMA ... RENAME on a schema that holds a table of the migration (the guard of the extension).
func (c *classifier) schemaStmt(t []sqlTok) stmtResult {
	i := skipWords(t, 2, "if", "exists")
	cascade := false
	for _, x := range t {
		if x.is("cascade") {
			cascade = true
		}
	}
	any := false
	for i < len(t) && t[i].isName() {
		if c.sc.table(tableKey{t[i].text, "*"}).InScope {
			any = true
		}
		i++
		if i < len(t) && t[i].isSym(",") {
			i++
			continue
		}
		break
	}
	if !any {
		return res(verdictNotAffected, "no_table_of_the_migration", "The schema holds no table of the migration.", "")
	}
	if t[0].is("alter") {
		if containsWord(t, "rename") {
			return refused("schema_holds_distributed_table", "A schema that holds a distributed table cannot be renamed.", "Move the tables out first, or leave the schema name as it is.")
		}
		return res(verdictNotAffected, "schema_not_renamed", "The statement does not rename the schema.", "")
	}
	if cascade {
		return refused("schema_holds_distributed_table", "DROP SCHEMA ... CASCADE of a schema that holds a distributed table is refused.", "Drop the tables one by one, then the schema.")
	}
	return unknown("schema_holds_distributed_table", "DROP SCHEMA of a schema that holds a distributed table: PostgreSQL refuses it while the schema is not empty, and the extension guards the drops.")
}

// firstColumnList reads the first parenthesised list at or after i and returns the plain column names in it (an expression is left out) and whether
// there was one.
func firstColumnList(t []sqlTok, i int) (cols []string, ok bool) {
	for i < len(t) && !t[i].isSym("(") {
		if t[i].is("include") || t[i].is("where") || t[i].is("with") {
			return nil, false
		}
		i++
	}
	if i >= len(t) {
		return nil, false
	}
	depth := 0
	elemStart := true
	for ; i < len(t); i++ {
		switch {
		case t[i].isSym("("):
			depth++
			elemStart = depth == 1
			if depth > 1 {
				elemStart = false
			}
		case t[i].isSym(")"):
			depth--
			if depth == 0 {
				return cols, true
			}
		case t[i].isSym(",") && depth == 1:
			elemStart = true
		default:
			if elemStart && depth == 1 && t[i].isName() {
				if i+1 < len(t) && (t[i+1].isSym("(") || t[i+1].isSym(".")) {
					elemStart = false
					continue
				}
				cols = append(cols, t[i].text)
			}
			elemStart = false
		}
	}
	return cols, true
}

// indexRunes finds sub in r at or after from, or -1. It scans once, so a text with many dollar quotes is read in linear time.
func indexRunes(r []rune, from int, sub []rune) int {
	for i := from; i+len(sub) <= len(r); i++ {
		if r[i] != sub[0] {
			continue
		}
		ok := true
		for k := 1; k < len(sub); k++ {
			if r[i+k] != sub[k] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}
