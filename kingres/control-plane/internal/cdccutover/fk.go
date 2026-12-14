// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdccutover

import (
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
)

// FKAction is a referential action of the target (the closed table of section 6 (e)).
type FKAction string

// The actions the target has.
const (
	ActNoAction   FKAction = "NO ACTION"
	ActRestrict   FKAction = "RESTRICT"
	ActCascade    FKAction = "CASCADE"
	ActSetNull    FKAction = "SET NULL"
	ActSetDefault FKAction = "SET DEFAULT"
)

// MapAction maps the text of a source's referential action to the target's, per kind. The second result is false for an action the target has no equal for (the
// foreign key is then reported and needs fk_skipped).
func MapAction(kind cdcmap.Kind, s string) (FKAction, bool) {
	t := strings.ToUpper(strings.TrimSpace(s))
	t = strings.ReplaceAll(t, "_", " ")
	switch kind {
	case cdcmap.DB2:
		// SYSCAT.REFERENCES.DELETERULE and UPDATERULE: A no action, C cascade, N set null, R restrict
		switch t {
		case "A":
			return ActNoAction, true
		case "C":
			return ActCascade, true
		case "N":
			return ActSetNull, true

		case "R":
			return ActRestrict, true
		}
		// the observer of the runner already names the rule in words (NO ACTION, CASCADE, ...): the words are read below
	case cdcmap.Oracle:
		// ALL_CONSTRAINTS.DELETE_RULE is CASCADE, SET NULL or NO ACTION; there is no update rule
		switch t {
		case "CASCADE":
			return ActCascade, true
		case "SET NULL":
			return ActSetNull, true
		case "NO ACTION", "":
			return ActNoAction, true
		}
		return "", false
	}
	switch t {
	case "NO ACTION":
		return ActNoAction, true
	case "RESTRICT":
		return ActRestrict, true
	case "CASCADE":
		return ActCascade, true
	case "SET NULL":
		return ActSetNull, true
	case "SET DEFAULT":
		return ActSetDefault, true
	}
	return "", false
}

// SourceFK is one foreign key as the observer read it from the source's catalog (read-only).
type SourceFK struct {
	Name       string
	Table      string // the referencing table
	Columns    []string
	RefTable   string
	RefColumns []string
	OnDelete   string
	OnUpdate   string
	// EnforcedBySource is false for Oracle's DISABLED, SQL Server's disabled or not trusted, and the like.
	EnforcedBySource bool
}

// FKContext is what the classification needs from the mirror and from the router.
type FKContext struct {
	Kind cdcmap.Kind
	// Mirrored says whether a source table is a mirrored table (not excluded).
	Mirrored func(table string) bool
	// IsPrimaryKey says whether the columns of the table are exactly its primary key on the target (the mirror carries no other unique key).
	IsPrimaryKey func(table string, columns []string) bool
	// RouterAccepts says whether the router accepts the constraint between the two tables' distributions (trial X18).
	RouterAccepts func(fk SourceFK) bool
}

// FKDisposition is what the cutover does with a foreign key.
type FKDisposition string

// The dispositions of a foreign key.
const (
	FKCreate FKDisposition = "create"
	// FKNotMirrored: a constraint to a table that is not mirrored is reported by name; no acknowledgement.
	FKNotMirrored FKDisposition = "reported_not_mirrored"
	// FKNeedsUnique: the referenced columns are a unique key other than the primary key.
	FKNeedsUnique FKDisposition = "fk_needs_unique"
	// FKNotSupported: the router refuses it for the tables' distribution.
	FKNotSupported FKDisposition = "fk_not_supported"
	// FKActionUnmapped: an action the target has no equal for.
	FKActionUnmapped FKDisposition = "fk_action_unmapped"
)

// FKDecision is the classification of one foreign key.
type FKDecision struct {
	FK          SourceFK
	Disposition FKDisposition
	OnDelete    FKAction
	OnUpdate    FKAction
	// Validate is false for a constraint the source did not enforce: it is created NOT VALID and left unvalidated.
	Validate bool
	// NeedsAck is the item the request must name (fk_skipped:<name>), "" when none.
	NeedsAck string
}

// AckFKSkippedPfx is the prefix of the acknowledgement of a foreign key that is not created.
const AckFKSkippedPfx = "fk_skipped:"

// ClassifyFK decides one foreign key (section 6 (e)). A foreign key is created after the level with NOT VALID and validated one at a time; one that cannot be created
// is reported, and where the administrator has to accept that the target will not have it the item fk_skipped:<name> is required.
func ClassifyFK(fk SourceFK, c FKContext) FKDecision {
	d := FKDecision{FK: fk, Validate: fk.EnforcedBySource}
	if !c.Mirrored(fk.Table) || !c.Mirrored(fk.RefTable) {
		d.Disposition = FKNotMirrored
		return d
	}
	od, ok1 := MapAction(c.Kind, fk.OnDelete)
	ou, ok2 := MapAction(c.Kind, fk.OnUpdate)
	if !ok1 || !ok2 {
		d.Disposition, d.NeedsAck = FKActionUnmapped, AckFKSkippedPfx+fk.Name
		return d
	}
	d.OnDelete, d.OnUpdate = od, ou
	if !c.IsPrimaryKey(fk.RefTable, fk.RefColumns) {
		d.Disposition, d.NeedsAck = FKNeedsUnique, AckFKSkippedPfx+fk.Name
		return d
	}
	if c.RouterAccepts != nil && !c.RouterAccepts(fk) {
		d.Disposition, d.NeedsAck = FKNotSupported, AckFKSkippedPfx+fk.Name
		return d
	}
	d.Disposition = FKCreate
	return d
}

// AddStatement is the text of ALTER TABLE ... ADD CONSTRAINT ... NOT VALID for a created foreign key. The names are quoted by the caller's quote function (rule R17:
// every identifier goes through quote_ident); the action words come from the closed table above.
func (d FKDecision) AddStatement(quote func(string) string, targetSchema string, constraint string) string {
	cols := make([]string, len(d.FK.Columns))
	for i, c := range d.FK.Columns {
		cols[i] = quote(c)
	}
	refs := make([]string, len(d.FK.RefColumns))
	for i, c := range d.FK.RefColumns {
		refs[i] = quote(c)
	}
	return fmt.Sprintf("ALTER TABLE %s.%s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s.%s (%s) ON DELETE %s ON UPDATE %s NOT VALID",
		quote(targetSchema), quote(d.FK.Table), quote(constraint), strings.Join(cols, ", "),
		quote(targetSchema), quote(d.FK.RefTable), strings.Join(refs, ", "), d.OnDelete, d.OnUpdate)
}
