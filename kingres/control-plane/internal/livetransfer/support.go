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

// Support is what the tables of a transfer need.
type Support struct {
	// Objects are the types and the domains in the order of the dump (a domain over an enum is after the enum), then the sequences.
	Objects []SupportObject
	// Sequences are the sequences whose values are set on the target: the carried ones and the ones that an identity column makes (schema.name, in order, once each).
	Sequences []string
}

// SupportOf reads what the tables need from the normalised dump. A candidate is used when a statement of the structure of a table of the transfer names it (a
// column type, an array of it, a default that calls nextval on it), when a table of the transfer owns it, or when a used domain is over it.
func SupportOf(pre, post string, tables []Table) (Support, error) {
	var sup Support
	sts, err := statementsOf(pre, post)
	if err != nil {
		return sup, err
	}
	rootOf := rootFinder(sts, tables)
	var text []string
	used := map[string]bool{}
	owner := map[string]string{}
	var identity []string
	for _, s := range sts {
		if !keptStatement(s) || s.Table == "" {
			continue
		}
		if _, ok := rootOf(s.Table); !ok {
			continue
		}
		if s.Verb != "alter sequence owned by" {
			text = append(text, s.Text)
		} else {
			used[s.Name] = true
			owner[s.Name], _ = rootOf(s.Table)
		}
		if seq := dumpnorm.IdentitySequence(s.Text); seq != "" && strings.HasPrefix(s.Verb, "alter table") {
			identity = append(identity, seq)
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
	for _, t := range text {
		for n := range dumpnorm.References(t) {
			if _, ok := cand[n]; ok {
				used[n] = true
			}
		}
	}
	// a used domain is over a type that it needs too
	for changed := true; changed; {
		changed = false
		for n, s := range cand {
			if !used[n] || s.Verb != "create domain" {
				continue
			}
			for r := range dumpnorm.References(s.Text) {
				if _, ok := cand[r]; ok && r != n && !used[r] {
					used[r] = true
					changed = true
				}
			}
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
	seen := map[string]bool{}
	for _, s := range sts { // types and domains first, in the order of the dump
		if s.Verb != "create type enum" && s.Verb != "create domain" {
			continue
		}
		if !used[s.Name] || seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		kind := KindType
		if s.Verb == "create domain" {
			kind = KindDomain
		}
		o, err := build(kind, s)
		if err != nil {
			return sup, err
		}
		sup.Objects = append(sup.Objects, o)
	}
	for _, s := range sts {
		if s.Verb != "create sequence" || !used[s.Name] || seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		o, err := build(KindSequence, s)
		if err != nil {
			return sup, err
		}
		o.Owner = owner[s.Name]
		sup.Objects = append(sup.Objects, o)
		sup.Sequences = append(sup.Sequences, s.Name)
	}
	for _, n := range identity {
		if !seen[n] {
			seen[n] = true
			sup.Sequences = append(sup.Sequences, n)
		}
	}
	return sup, nil
}
