// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The incoming direction (design section 11): the names and the statements on the other server, as text. Nothing here connects. The
// replication commands are the text of the walsender protocol of PostgreSQL 15 to 19 (the option list in parentheses, which 15 accepts).

// PrivateDatabaseName is the database the transfer fills before the finish renames it: kingres_transfer_<id>_<name_hex>. It carries the
// random part like every name that can be met by a lookup, so a restored system database whose ids restart never takes another
// transfer's database for its own.
func PrivateDatabaseName(i Identity) (string, error) {
	if err := i.Validate(); err != nil {
		return "", err
	}
	return fmt.Sprintf("kingres_transfer_%d_%s", i.ID, i.NameHex), nil
}

// SourcePublicationName is the publication on the source, and the main slot has the same name: kingres_xfer_<id>.
func SourcePublicationName(id int64) (string, error) { return PublicationName(id) }

// SourceMainSlot is the main slot on the source.
func SourceMainSlot(id int64) (string, error) { return PublicationName(id) }

// CopySlotName is the temporary slot that one copier makes for the snapshot of one table: kingres_xfer_<id>_c<n>.
func CopySlotName(id int64, n int) (string, error) {
	p, err := PublicationName(id)
	if err != nil {
		return "", err
	}
	if n < 0 {
		return "", fmt.Errorf("%w: the copier number is negative", ErrName)
	}
	return p + "_c" + strconv.Itoa(n), nil
}

// CreateSourcePublication makes the publication of the selected tables on the source. publish_via_partition_root is on when any selected
// table is partitioned or has partitions, so the rows arrive under the root's name. Truncate is published: the applier empties the table in the cluster.
func CreateSourcePublication(id int64, tables []Table, viaRoot bool) (Stmt, error) {
	name, err := SourcePublicationName(id)
	if err != nil {
		return Stmt{}, err
	}
	if len(tables) == 0 {
		return Stmt{}, fmt.Errorf("%w: a publication without tables is not made", ErrPlan)
	}
	list, err := tableList(tables)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: fmt.Sprintf("CREATE PUBLICATION %s FOR TABLE %s WITH (publish = 'insert, update, delete, truncate', publish_via_partition_root = %t)", sqlx.MustIdent(name), list, viaRoot)}, nil
}

// DropSourcePublication removes it at the end. A publication that the source's administrator made (options.sourcePublication) is never
// dropped by the transfer: the caller does not call this for it.
func DropSourcePublication(id int64) (Stmt, error) {
	name, err := SourcePublicationName(id)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "DROP PUBLICATION IF EXISTS " + sqlx.MustIdent(name).String()}, nil
}

// CreateMainSlotCommand makes the main slot on the replication connection. SNAPSHOT 'nothing' exports no snapshot: the copy has its own
// temporary slot for each table, and the main slot only holds the WAL from its consistent point C0.
func CreateMainSlotCommand(id int64) (string, error) {
	n, err := SourceMainSlot(id)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("CREATE_REPLICATION_SLOT %s LOGICAL pgoutput (SNAPSHOT 'nothing')", sqlx.MustIdent(n)), nil
}

// CreateCopySlotCommand makes a copier's temporary slot with SNAPSHOT 'use', which leaves the snapshot to the transaction that the
// copier opened (BEGIN READ ONLY ISOLATION LEVEL REPEATABLE READ) and returns the table's consistent point copy_lsn.
func CreateCopySlotCommand(id int64, n int) (string, error) {
	s, err := CopySlotName(id, n)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("CREATE_REPLICATION_SLOT %s TEMPORARY LOGICAL pgoutput (SNAPSHOT 'use')", sqlx.MustIdent(s)), nil
}

// StartReplicationCommand starts the stream of the main slot at lsn with the protocol of version 1 (whole committed transactions).
func StartReplicationCommand(id int64, lsn LSN, pubs ...string) (string, error) {
	slot, err := SourceMainSlot(id)
	if err != nil {
		return "", err
	}
	if len(pubs) == 0 {
		pub, err := SourcePublicationName(id)
		if err != nil {
			return "", err
		}
		pubs = []string{pub}
	}
	var lits []string
	for _, p := range pubs {
		if strings.Contains(p, ",") {
			return "", fmt.Errorf("%w: a publication name with a comma", ErrName)
		}
		lits = append(lits, p)
	}
	lp, err := sqlx.QuoteLiteral(strings.Join(lits, ","))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("START_REPLICATION SLOT %s LOGICAL %s (proto_version '1', publication_names %s)", sqlx.MustIdent(slot), lsn, lp), nil
}

// DropMainSlot ends the walsender that holds the slot and drops it on the source (the same two statements as on a group).
func DropMainSlot(id int64) ([]Stmt, error) {
	n, err := SourceMainSlot(id)
	if err != nil {
		return nil, err
	}
	return DropSlot(n), nil
}

// InsertOnlyPublicationName is the second publication of a transfer: it carries the tables that have no key, with inserts (and truncates) only. A table without a replica
// identity that a publication publishes updates for makes every UPDATE and DELETE of the source's own application fail (PostgreSQL refuses them), so such a table is never put
// in the main publication (design P7; review H1).
func InsertOnlyPublicationName(id int64) (string, error) {
	n, err := PublicationName(id)
	if err != nil {
		return "", err
	}
	return n + "_i", nil
}

// CreateInsertOnlyPublication makes the publication of the tables without a key.
func CreateInsertOnlyPublication(id int64, tables []Table, viaRoot bool) (Stmt, error) {
	name, err := InsertOnlyPublicationName(id)
	if err != nil {
		return Stmt{}, err
	}
	if len(tables) == 0 {
		return Stmt{}, fmt.Errorf("%w: a publication without tables is not made", ErrPlan)
	}
	list, err := tableList(tables)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: fmt.Sprintf("CREATE PUBLICATION %s FOR TABLE %s WITH (publish = 'insert, truncate', publish_via_partition_root = %t)", sqlx.MustIdent(name), list, viaRoot)}, nil
}

// DropPublicationNamed drops a publication of the transfer by name.
func DropPublicationNamed(name string) Stmt {
	return Stmt{SQL: "DROP PUBLICATION IF EXISTS " + sqlx.MustIdent(name).String()}
}
