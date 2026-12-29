// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnaming"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// CreatePublicationSQL makes the publication of the mirror's tables ("schema.name", at most what the person selected; every action; no row filter, no column list).
func CreatePublicationSQL(mirrorID int64, tables [][2]string) (string, error) {
	if len(tables) == 0 {
		return "", fmt.Errorf("cdcnative: a publication needs a table")
	}
	var qs []string
	for _, t := range tables {
		q, err := qualified(t[0], t[1])
		if err != nil {
			return "", err
		}
		qs = append(qs, q)
	}
	name, err := sqlx.NewIdent(SlotName(mirrorID))
	if err != nil {
		return "", err
	}
	return "CREATE PUBLICATION " + name.String() + " FOR TABLE " + strings.Join(qs, ", ") + " WITH (publish = 'insert, update, delete, truncate')", nil
}

// CreateSlotCommand is the replication command that makes the slot with no snapshot of its own (the consistent point is the start of the stream; the initial copy of
// a table is the incremental snapshot). The answer is one row: slot name, consistent point, snapshot name, plugin.
func CreateSlotCommand(mirrorID int64) (string, error) {
	n, err := sqlx.NewIdent(SlotName(mirrorID))
	if err != nil {
		return "", err
	}
	return "CREATE_REPLICATION_SLOT " + n.String() + " LOGICAL pgoutput (SNAPSHOT 'nothing')", nil
}

// StartCommand starts the stream at lsn with the protocol of version 1 (whole committed transactions) and the option messages, so the watermarks arrive (PostgreSQL 14
// or later).
func StartCommand(mirrorID int64, lsn uint64) (string, error) {
	n, err := sqlx.NewIdent(SlotName(mirrorID))
	if err != nil {
		return "", err
	}
	lit, err := sqlx.QuoteLiteral(SlotName(mirrorID) + "," + InsertPublicationName(mirrorID))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("START_REPLICATION SLOT %s LOGICAL %X/%X (proto_version '1', publication_names %s, messages 'true')", n.String(), uint32(lsn>>32), uint32(lsn), lit), nil
}

// DropSlotStatement drops the slot of a mirror when no walsender uses it (a slot that does not exist, or one that is in use, is left: not an error). The caller reads the slot
// afterwards and drops the publications only when it is gone: a runner that is still connected keeps its publications.
func DropSlotStatement(mirrorID int64) string {
	lit, _ := sqlx.QuoteLiteral(SlotName(mirrorID))
	return "SELECT pg_catalog.pg_drop_replication_slot(slot_name) FROM pg_catalog.pg_replication_slots WHERE slot_name = " + lit + " AND NOT active"
}

// DropPublicationsSQL drops the two publications of a mirror (as the source.s role that made them); one that does not exist is not an error. They go after the slot, never before it.
func DropPublicationsSQL(mirrorID int64) []string {
	n, _ := sqlx.NewIdent(SlotName(mirrorID))
	return []string{
		"DROP PUBLICATION IF EXISTS " + n.String(),
		"DROP PUBLICATION IF EXISTS " + sqlx.MustIdent(InsertPublicationName(mirrorID)).String(),
	}
}

// DropSlotSQL is the slot and then the publications, for a caller that has made sure that no stream uses the slot.
func DropSlotSQL(mirrorID int64) []string {
	return append([]string{DropSlotStatement(mirrorID)}, DropPublicationsSQL(mirrorID)...)
}

// InsertPublicationName is the second publication of a mirror: the tables with no key, which publish inserts only. A table with no replica identity in a publication that
// publishes updates or deletes makes every UPDATE and DELETE of the source's own application fail, so such a table must never be in the first one (review of phase 24, H1).
func InsertPublicationName(mirrorID int64) string { return SlotName(mirrorID) + "_ins" }

// CreatePublicationsSQL makes both publications in the order to run them in one transaction: the first for the tables with a key (every action), the second for the tables with no
// key (inserts only). Both exist after it, one of them possibly with no table, because the stream is started naming both.
//
// generated makes both publish the stored generated columns too (PostgreSQL 18 and later: without it the values of such a column never leave the source).
func CreatePublicationsSQL(mirrorID int64, keyed, keyless [][2]string, generated bool) ([]string, error) {
	n, err := sqlx.NewIdent(SlotName(mirrorID))
	if err != nil {
		return nil, err
	}
	ni, err := sqlx.NewIdent(InsertPublicationName(mirrorID))
	if err != nil {
		return nil, err
	}
	gen := ""
	if generated {
		gen = ", publish_generated_columns = stored"
	}
	out := []string{
		"CREATE PUBLICATION " + n.String() + " WITH (publish = 'insert, update, delete, truncate'" + gen + ")",
		"CREATE PUBLICATION " + ni.String() + " WITH (publish = 'insert'" + gen + ")",
	}
	for _, g := range []struct {
		name   string
		tables [][2]string
	}{{n.String(), keyed}, {ni.String(), keyless}} {
		var qs []string
		for _, t := range g.tables {
			q, err := qualified(t[0], t[1])
			if err != nil {
				return nil, err
			}
			qs = append(qs, q)
		}
		if len(qs) > 0 {
			out = append(out, "ALTER PUBLICATION "+g.name+" ADD TABLE "+strings.Join(qs, ", "))
		}
	}
	return out, nil
}

// SlotName is the slot and the publication of a mirror at its source: the name stored with the mirror (cdcnaming, ADR 0086).
func SlotName(mirrorID int64) string { return cdcnaming.SlotName(mirrorID) }
