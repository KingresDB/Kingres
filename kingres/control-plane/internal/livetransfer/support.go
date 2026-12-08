// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/dumpnorm"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The objects that the tables of a push need and that are not tables (design section 27.16): the enum types and the domains that a column has, the sequences that a
// default takes its value from or that a table owns. They are made on the target before the tables, each with the marker of the transfer, and their statements are
// the ones of the normalised dump (the closed list of verbs of structure.go).

// SupportObject is one object that is made before the tables.
type SupportObject struct {
	Kind  string // KindType (an enum), KindDomain or KindSequence
	Name  string // schema.name, unquoted
	Stmts []Stmt // the schema (when it is not public) and the statement of the dump
	// Owner is the table of the transfer that owns a sequence (schema.name of the table, or of the table that a partition belongs to): dropping that table drops the
	// sequence with it, so a table that is made again makes its sequences again.
	Owner string
}

// Support is what the tables of a transfer need. The sequences whose values are set are not listed here: they are found on the target (Target.TableSequences), so
// an identity column's sequence and a sequence of an adopted table are set too.
type Support struct {
	// Objects are the sequences, then the types and the domains in the order of the dump (a domain over an enum is after the enum).
	Objects []SupportObject
	// Needed are the objects that only adopted tables use: not made, required on the target.
	Needed []SupportRef
}

// SupportRef names an object that must be on the target.
type SupportRef struct {
	Kind string
	Name string
}

// SupportOf reads what the tables need from the normalised dump. A candidate is used when a statement of the structure of a table of the transfer names it (a
// column type, an array of it, a default that calls nextval on it), when a table of the transfer owns it, or when a used object is over it (a domain over an enum, a
// domain default that calls nextval). adopt names the tables that exist on the target already: what only they use is not made but listed in Needed, and the
// preflight requires it on the target (review F5). Sequences are listed before types and domains, so a domain default that calls nextval finds its sequence (F11).
func SupportOf(pre, post string, tables []Table, adopt map[string]bool) (Support, error) {
	var sup Support
	sts, err := statementsOf(pre, post)
	if err != nil {
		return sup, err
	}
	rootOf := rootFinder(sts, tables)
	var text, adoptedText []string
	used := map[string]bool{}
	usedAdopted := map[string]bool{}
	owner := map[string]string{}
	for _, s := range sts {
		if !keptStatement(s) || s.Table == "" {
			continue
		}
		root, ok := rootOf(s.Table)
		if !ok {
			continue
		}
		isAdopted := adopt[root]
		switch {
		case s.Verb != "alter sequence owned by" && isAdopted:
			adoptedText = append(adoptedText, s.Text)
		case s.Verb != "alter sequence owned by":
			text = append(text, s.Text)
		case isAdopted:
			usedAdopted[s.Name] = true
		default:
			used[s.Name] = true
			owner[s.Name] = root
		}
	}
	cand := map[string]dumpnorm.Statement{}
	for _, s := range sts {
		switch s.Verb {
		case "create sequence", "create type enum", "create domain":
			if s.Name != "" {
				cand[s.Name] = s
			}
		}
	}
	mark := func(texts []string, into map[string]bool) {
		for _, t := range texts {
			for n := range dumpnorm.References(t) {
				if _, ok := cand[n]; ok {
					into[n] = true
				}
			}
		}
	}
	mark(text, used)
	mark(adoptedText, usedAdopted)
	// a used domain needs what it is over (a type, a sequence of its default) too
	closure := func(set map[string]bool) {
		for changed := true; changed; {
			changed = false
			for n, s := range cand {
				if !set[n] || s.Verb != "create domain" {
					continue
				}
				for r := range dumpnorm.References(s.Text) {
					if _, ok := cand[r]; ok && r != n && !set[r] {
						set[r] = true
						changed = true
					}
				}
			}
		}
	}
	closure(used)
	closure(usedAdopted)
	for n := range used {
		if strings.Count(n, ".") != 1 { // review F9: the name is kept as schema.name and cut at the dot
			return sup, fmt.Errorf("%w: the name %q of an object that the tables need has a dot in it", ErrPlan, n)
		}
	}
	for n := range usedAdopted {
		if strings.Count(n, ".") != 1 {
			return sup, fmt.Errorf("%w: the name %q of an object that the tables need has a dot in it", ErrPlan, n)
		}
	}
	build := func(kind string, s dumpnorm.Statement) (SupportObject, error) {
		schema, name := splitTable(s.Name)
		o := SupportObject{Kind: kind, Name: s.Name}
		if schema != "public" {
			id, err := sqlx.NewIdent(schema)
			if err != nil {
				return o, err
			}
			o.Stmts = append(o.Stmts, Stmt{SQL: "CREATE SCHEMA IF NOT EXISTS " + id.String()})
		}
		if _, err := sqlx.QualifiedIdent(schema, name); err != nil {
			return o, fmt.Errorf("%w: a name of the structure is not usable", ErrPlan)
		}
		o.Stmts = append(o.Stmts, Stmt{SQL: s.Text})
		return o, nil
	}
	kindOf := func(s dumpnorm.Statement) string {
		switch s.Verb {
		case "create sequence":
			return KindSequence
		case "create domain":
			return KindDomain
		}
		return KindType
	}
	seen := map[string]bool{}
	// sequences first, then types and domains in the order of the dump
	for _, pass := range []func(string) bool{func(v string) bool { return v == "create sequence" }, func(v string) bool { return v != "create sequence" }} {
		for _, s := range sts {
			if _, ok := cand[s.Name]; !ok || cand[s.Name].Text != s.Text || !pass(s.Verb) || seen[s.Name] {
				continue
			}
			switch {
			case used[s.Name]:
				seen[s.Name] = true
				o, err := build(kindOf(s), s)
				if err != nil {
					return sup, err
				}
				o.Owner = owner[s.Name]
				sup.Objects = append(sup.Objects, o)
			case usedAdopted[s.Name]:
				seen[s.Name] = true
				sup.Needed = append(sup.Needed, SupportRef{Kind: kindOf(s), Name: s.Name})
			}
		}
	}
	return sup, nil
}
