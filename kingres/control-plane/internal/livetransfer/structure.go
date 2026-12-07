// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/dumpnorm"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The structure of the tables of a push (design section 27.12, W4): the statements that make one table on the target are picked out of the normalised pre-data
// of the database. Nothing is invented from text and nothing outside a closed list of verbs is kept, so a statement of the dump that is not about a table of the
// transfer, or that would change who owns what, never reaches the target.

// structureVerbs are the verbs that are kept, as dumpnorm.Statements words them. "alter table owner to" and every other action are dropped.
var structureVerbs = []string{"create table", "create index", "create unique index", "alter table add", "alter table alter", "alter table replica"}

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
func StructureOf(pre string, tables []Table) (func(Table) ([]Stmt, error), error) {
	sts, err := dumpnorm.Statements(pre)
	if err != nil {
		return nil, fmt.Errorf("%w: the structure cannot be read", ErrPlan)
	}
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
	rootOf := func(name string) (string, bool) {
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
	by := map[string][]Stmt{}
	made := map[string]bool{}
	for _, s := range sts {
		if !keptVerb(s.Verb) || s.Table == "" {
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
