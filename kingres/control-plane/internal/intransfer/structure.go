// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/dumpnorm"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlshape"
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
		kind, constraint := shapeKind(s.Text)
		switch {
		case kind == "CREATE INDEX":
			st.Indexes = append(st.Indexes, s.Text)
		case kind == "ALTER TABLE ADD CONSTRAINT" && constraint == "FOREIGN KEY":
			st.ForeignKeys = append(st.ForeignKeys, s.Text)
		case kind == "ALTER TABLE ADD CONSTRAINT" && (constraint == "PRIMARY KEY" || constraint == "UNIQUE" || constraint == "CHECK"):
			st.Pre = append(st.Pre, s.Text)
		case kind == "ALTER TABLE REPLICA IDENTITY":
			// the replica identity of the source is no property of the target
		case ownerRe.MatchString(s.Text):
			// the owner of the source is no property of the target
		case s.Table != "":
			st.Refused = append(st.Refused, s.Verb+" "+s.Table)
		default:
			st.Pre = append(st.Pre, s.Text)
		}
	}
	return st, nil
}

// ownerRe is ALTER TABLE ... OWNER TO, which the grammar of the shape does not accept (the dump of the source names an owner that is no property of the target).
var ownerRe = regexp.MustCompile(`(?is)^\s*ALTER\s+TABLE\s+(?:ONLY\s+)?(?:"(?:[^"]|"")+"|[^\s".]+)(?:\.(?:"(?:[^"]|"")+"|[^\s".]+))?\s+OWNER\s+TO\s`)

// shapeKind reads one statement with the grammar of the shape and returns its kind (for example "CREATE INDEX", "ALTER TABLE ADD CONSTRAINT") and, for a constraint, its
// kind (PRIMARY KEY, UNIQUE, CHECK, FOREIGN KEY, EXCLUDE). A statement the grammar refuses has the kind "" (the caller decides what a statement of no known kind is).
// The words of the text are never searched: a CHECK that names FOREIGN KEY in a string is a CHECK.
func shapeKind(text string) (kind, constraint string) {
	plan, err := sqlshape.ParseFile(strings.NewReader(strings.TrimRight(text, "; \n")+";\n"), "structure", sqlshape.Hints{})
	if err != nil || len(plan.Statements) != 1 || len(plan.Refused) != 0 {
		return "", ""
	}
	return plan.Statements[0].Kind, plan.Statements[0].Constraint
}
