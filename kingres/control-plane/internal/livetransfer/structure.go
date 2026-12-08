// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/dumpnorm"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The structure of the tables of a push (design section 27.12, W4): the statements that make one table on the target are picked out of the normalised pre-data
// of the database. Nothing is invented from text and nothing outside a closed list of verbs is kept, so a statement of the dump that is not about a table of the
// transfer, or that would change who owns what, never reaches the target.

// structureVerbs are the verbs that are kept, as dumpnorm.Statements words them. "alter table owner to" and every other action are dropped.
var structureVerbs = []string{"create table", "create index", "create unique index", "alter table add", "alter table alter", "alter table replica", "alter sequence owned by"}

func keptVerb(v string) bool {
	for _, k := range structureVerbs {
		if v == k || strings.HasPrefix(v, k+" ") {
			return true
		}
	}
	return false
}

// StructureOf returns the function that gives the statements of one table. pre is the normalised pre-data of the database and tables are the tables of the
// transfer; a table whose CREATE TABLE is not in pre is an error when it is asked for (never an empty structure).
func StructureOf(pre, post string, tables []Table) (func(Table) ([]Stmt, error), error) {
	sts, err := statementsOf(pre, post)
	if err != nil {
		return nil, fmt.Errorf("%w: the structure cannot be read", ErrPlan)
	}
	rootOf := rootFinder(sts, tables)
	by := map[string][]Stmt{}
	made := map[string]bool{}
	for _, s := range sts {
		if !keptStatement(s) || s.Table == "" {
			continue
		}
		root, ok := rootOf(s.Table)
		if !ok {
			continue
		}
		if s.Verb == "create table" && s.Table == root {
			made[root] = true
		}
		by[root] = append(by[root], Stmt{SQL: s.Text})
	}
	return func(t Table) ([]Stmt, error) {
		key := t.Schema + "." + t.Name
		if !made[key] {
			return nil, fmt.Errorf("%w: the structure of a table of the transfer is not in the schema of the database", ErrPlan)
		}
		var out []Stmt
		if t.Schema != "public" {
			id, err := sqlx.NewIdent(t.Schema)
			if err != nil {
				return nil, err
			}
			out = append(out, Stmt{SQL: "CREATE SCHEMA IF NOT EXISTS " + id.String()})
		}
		return append(out, by[key]...), nil
	}, nil
}

// rootFinder returns the function that says which table of the transfer a table of the dump belongs to: itself, or the table that it is a partition of.
func rootFinder(sts []dumpnorm.Statement, tables []Table) func(string) (string, bool) {
	roots := map[string]bool{}
	for _, t := range tables {
		roots[t.Schema+"."+t.Name] = true
	}
	parent := map[string]string{}
	for _, s := range sts {
		if s.Verb == "create table" && s.Parent != "" {
			parent[s.Table] = s.Parent
		}
	}
	return func(name string) (string, bool) {
		for i := 0; i < 64; i++ {
			if roots[name] {
				return name, true
			}
			p, ok := parent[name]
			if !ok {
				return "", false
			}
			name = p
		}
		return "", false
	}
}

// carriedConstraint matches the only constraints that a push carries: a primary key and a unique constraint. They are what the apply worker of the target finds the row of
// an update or a delete by. A foreign key would need every table it names to exist first and would make the apply order matter, a check constraint may name a function
// the target lacks, and an exclusion constraint needs an extension; none of them is carried, and the preflight note says so.
var carriedConstraint = regexp.MustCompile(`(?is)^\s*alter\s+table\s+(only\s+)?("[^"]*"|[\w$]+)(\.("[^"]*"|[\w$]+))?\s+add\s+(constraint\s+("[^"]*"|[\w$]+)\s+)?(primary\s+key|unique)\b`)

func keptStatement(s dumpnorm.Statement) bool {
	if !keptVerb(s.Verb) || s.Multi {
		return false
	}
	if s.Verb == "alter table add" || strings.HasPrefix(s.Verb, "alter table add ") {
		return carriedConstraint.MatchString(s.Text)
	}
	return true
}

// statementsOf reads the pre-data and the post-data in the order pg_dump puts them: the tables first, then the constraints, the indexes and the replica identity,
// which pg_dump keeps in the post-data (a table made from the pre-data alone has no primary key and no replica identity, so the first update on the source would
// stop the apply worker of the target for good).
func statementsOf(pre, post string) ([]dumpnorm.Statement, error) {
	a, err := dumpnorm.Statements(pre)
	if err != nil {
		return nil, fmt.Errorf("%w: the structure cannot be read", ErrPlan)
	}
	b, err := dumpnorm.Statements(post)
	if err != nil {
		return nil, fmt.Errorf("%w: the structure cannot be read", ErrPlan)
	}
	return append(a, b...), nil
}

var primaryKeyRE = regexp.MustCompile(`(?is)\bprimary\s+key\b`)

// IdentityCarried says, for each table of the transfer (as "schema.name"), whether the structure of a push gives the target a way to find a row: a primary key, or a
// replica identity of the kinds that are carried (full, or an index). A table with user partitions has one when every partition has one (the leaves are what the
// apply worker looks at) or when the table itself has. The preflight refuses a published table that is not carried.
func IdentityCarried(pre, post string, tables []Table) (map[string]bool, error) {
	sts, err := statementsOf(pre, post)
	if err != nil {
		return nil, err
	}
	has := map[string]bool{}
	children := map[string][]string{}
	for _, s := range sts {
		if s.Verb == "create table" && s.Parent != "" {
			children[s.Parent] = append(children[s.Parent], s.Table)
		}
		if !keptStatement(s) || s.Table == "" {
			continue
		}
		low := strings.ToLower(s.Text)
		switch {
		case strings.HasPrefix(s.Verb, "alter table add"):
			if primaryKeyRE.MatchString(s.Text) {
				has[s.Table] = true
			}
		case strings.HasPrefix(s.Verb, "alter table replica"):
			if strings.Contains(low, "replica identity full") || strings.Contains(low, "replica identity using index") {
				has[s.Table] = true
			}
		}
	}
	var leafOK func(name string, depth int) bool
	leafOK = func(name string, depth int) bool {
		if has[name] {
			return true
		}
		kids := children[name]
		if len(kids) == 0 || depth > 32 {
			return false
		}
		for _, k := range kids {
			if !leafOK(k, depth+1) {
				return false
			}
		}
		return true
	}
	out := map[string]bool{}
	for _, t := range tables {
		out[t.Schema+"."+t.Name] = leafOK(t.Schema+"."+t.Name, 0)
	}
	return out, nil
}
