// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer

import (
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/dumpnorm"
)

// Structure is the normalised structure of the source cut into the parts that an incoming transfer makes at different times (design section 11): Pre is what is
// made while the private database is empty (schemas, types, domains, sequences, the selected tables, their primary and unique keys), Indexes are made by the
// postcopy (after the copy), ForeignKeys at the cutover. Every part is a list of statements in the order of the dump.
type Structure struct {
	Pre, Indexes, ForeignKeys []string
	// Refused names a statement of the dump that is about a selected table and is none of the kinds above (a trigger, a rule, a policy): the kind and the table, never the text.
	Refused []string
}

// SplitStructure picks, out of the normalised pre-data and post-data, the statements of the selected tables ("schema.name") and sorts them by when they are made.
// A statement that is about no table (a schema, a type, a domain, a sequence, an extension) is kept in Pre. A statement about a table that was not selected is dropped.
func SplitStructure(out dumpnorm.Output, selected []string) (Structure, error) {
	sel := map[string]bool{}
	for _, s := range selected {
		sel[s] = true
	}
	var st Structure
	pre, err := dumpnorm.Statements(out.Pre)
	if err != nil {
		return st, fmt.Errorf("intransfer: the structure cannot be read: %w", err)
	}
	post, err := dumpnorm.Statements(out.Post)
	if err != nil {
		return st, fmt.Errorf("intransfer: the structure cannot be read: %w", err)
	}
	for _, s := range pre {
		if s.Table != "" && !sel[s.Table] {
			continue
		}
		st.Pre = append(st.Pre, s.Text)
	}
	for _, s := range post {
		if s.Table != "" && !sel[s.Table] {
			continue
		}
		up := strings.ToUpper(s.Text)
		switch {
		case strings.HasPrefix(s.Verb, "create index") || strings.HasPrefix(s.Verb, "create unique index"):
			st.Indexes = append(st.Indexes, s.Text)
		case strings.HasPrefix(s.Verb, "alter table") && strings.Contains(up, "FOREIGN KEY"):
			st.ForeignKeys = append(st.ForeignKeys, s.Text)
		case strings.HasPrefix(s.Verb, "alter table") && (strings.Contains(up, "PRIMARY KEY") || strings.Contains(up, " UNIQUE")):
			st.Pre = append(st.Pre, s.Text)
		case strings.HasPrefix(s.Verb, "alter table") && strings.Contains(up, "REPLICA IDENTITY"):
			// the replica identity of the source is no property of the target
		case strings.HasPrefix(s.Verb, "alter table") && strings.Contains(up, "OWNER TO"):
		case s.Table != "":
			st.Refused = append(st.Refused, s.Verb+" "+s.Table)
		default:
			st.Pre = append(st.Pre, s.Text)
		}
	}
	return st, nil
}
