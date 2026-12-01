// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package local is the server side of Warm-up (phase 20, design sections 10 and 11): on one instance it resolves the relations of a table from the
// catalog of that instance (never from a stored list), orders them, and warms one relation by chunks. It decides nothing about what to warm. It
// opens no session itself: the caller gives a connection that already has search_path = pg_catalog, default_transaction_read_only = on and the
// lock and statement timeouts of the kind of session (the cluster service builds them in a later step). Every statement names every object with its
// schema and casts every argument, so it runs the same under the forced search path.
package local

import (
	"context"
	"crypto/md5" //nolint:gosec // a signature of a plan, not a security use
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Querier is what the statements need (a pgx connection or a transaction).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Errors of the resolution. The codes are the problem codes of the contract.
var (
	// ErrAbsent: the table is not on this instance (on the anchor that is tableMissing, anywhere else the instance has nothing to warm).
	ErrAbsent = errors.New("the table is not on this instance")
	// ErrNotWarmable: an unlogged table, or an access method other than heap and kingres_columnar (table_not_warmable).
	ErrNotWarmable = errors.New("table_not_warmable")
	// ErrTooManyRelations: the policy has more relations on this instance than limits.maxRelationsPerPolicy.
	ErrTooManyRelations = errors.New("the policy has too many relations on this instance")
	// ErrNewestNotBuilt: the choice of the newest partitions is not built in this version.
	ErrNewestNotBuilt = errors.New("newest_not_supported")
)

// Kind of a relation of a plan.
const (
	KindHeap     = "heap"
	KindIndex    = "index"
	KindToast    = "toast"
	KindColumnar = "columnar"
)

// Options are the options of a policy that the resolution needs.
type Options struct {
	Indexes       bool
	Toast         bool
	NewestN       int // 0: all partitions
	MaxRelations  int // 0: no cap
	AllowedAccess map[string]bool
}

// Root is the answer of R1.
type Root struct {
	OID       uint32
	DBOID     uint32
	Relkind   string
	Signature string
}

// Relation is one relation of a plan.
type Relation struct {
	OID      uint32
	Name     string // schema.name as the instance has it
	Kind     string
	Filenode uint32
	Relpages int64
	Leaf     uint32 // the leaf that owns an index or a toast relation (0 for a leaf)
}

// Plan is the ordered list of relations of one policy on one instance and the signature of the set.
type Plan struct {
	Root      Root
	Relations []Relation
	Signature string // md5 of the sorted OIDs: a change is a new plan
}

const sqlR1 = `SELECT c.oid, d.oid AS dboid, c.relkind::pg_catalog.text,
       (SELECT pg_catalog.md5(pg_catalog.string_agg(a.attname::pg_catalog.text || ':' || a.atttypid::pg_catalog.regtype::pg_catalog.text,
                                                    ','::pg_catalog.text ORDER BY a.attnum))
          FROM pg_catalog.pg_attribute a
         WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped) AS signature
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
JOIN pg_catalog.pg_database d ON d.datname = pg_catalog.current_database()
WHERE n.nspname = $1::pg_catalog.name AND c.relname = $2::pg_catalog.name
  AND c.relkind IN ('r'::pg_catalog."char", 'p'::pg_catalog."char") AND NOT c.relispartition`

// ReadRoot runs R1. ErrAbsent when there is no row.
func ReadRoot(ctx context.Context, q Querier, schema, table string) (Root, error) {
	var r Root
	var sig *string
	err := q.QueryRow(ctx, sqlR1, schema, table).Scan(&r.OID, &r.DBOID, &r.Relkind, &sig)
	if errors.Is(err, pgx.ErrNoRows) {
		return Root{}, ErrAbsent
	}
	if err != nil {
		return Root{}, err
	}
	if sig != nil {
		r.Signature = *sig
	}
	return r, nil
}

const sqlR2 = `WITH RECURSIVE tree(oid, parent, depth) AS (
    SELECT $1::pg_catalog.oid, NULL::pg_catalog.oid, 0
  UNION ALL
    SELECT i.inhrelid, i.inhparent, t.depth + 1
    FROM pg_catalog.pg_inherits i JOIN tree t ON i.inhparent = t.oid
    JOIN pg_catalog.pg_class pc ON pc.oid = i.inhrelid AND pc.relispartition
    WHERE NOT i.inhdetachpending)
SELECT t.oid, t.parent, c.relname::pg_catalog.text, n.nspname::pg_catalog.text, c.relkind::pg_catalog.text, c.relpersistence::pg_catalog.text, c.relpages::pg_catalog.int8,
       c.reltoastrelid, COALESCE(pg_catalog.pg_relation_filenode(c.oid::pg_catalog.regclass), 0::pg_catalog.oid), COALESCE(am.amname::pg_catalog.text, ''::pg_catalog.text)
FROM tree t
JOIN pg_catalog.pg_class c ON c.oid = t.oid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_catalog.pg_am am ON am.oid = c.relam
ORDER BY t.oid`

const sqlR2b = `SELECT i.indrelid, i.indexrelid, ci.relname::pg_catalog.text, n.nspname::pg_catalog.text, ci.relpages::pg_catalog.int8, COALESCE(pg_catalog.pg_relation_filenode(ci.oid::pg_catalog.regclass), 0::pg_catalog.oid)
FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class ci ON ci.oid = i.indexrelid JOIN pg_catalog.pg_namespace n ON n.oid = ci.relnamespace
WHERE i.indrelid = ANY ($1::pg_catalog.oid[]) AND i.indisvalid AND ci.relkind = 'i'::pg_catalog."char"
ORDER BY i.indrelid, i.indexrelid`

const sqlToast = `SELECT c.oid, c.reltoastrelid, n.nspname::pg_catalog.text, c.relname::pg_catalog.text, c.relpages::pg_catalog.int8, COALESCE(pg_catalog.pg_relation_filenode(c.oid::pg_catalog.regclass), 0::pg_catalog.oid)
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.oid = ANY ($1::pg_catalog.oid[])`

type node struct {
	oid, parent  uint32
	hasParent    bool
	name, schema string
	relkind      string
	persistence  string
	relpages     int64
	toast        uint32
	filenode     uint32
	am           string
}

// Resolve resolves the relations of the table on this instance: R1 (the root), R2 (the tree without a relation lock), R2b (indexes and TOAST).
// The leaves are the rows of kind r or m with no child; intermediate partitions are never planned. An unlogged root or leaf, or a leaf of another
// access method than heap and kingres_columnar, is ErrNotWarmable. The order is the same for the same catalog, so a cursor stays valid: indexes
// first, then the heap, then the TOAST relation, and the leaves by OID.
func Resolve(ctx context.Context, q Querier, schema, table string, o Options) (Plan, error) {
	if o.NewestN > 0 {
		return Plan{}, ErrNewestNotBuilt
	}
	root, err := ReadRoot(ctx, q, schema, table)
	if err != nil {
		return Plan{}, err
	}
	rows, err := q.Query(ctx, sqlR2, root.OID)
	if err != nil {
		return Plan{}, err
	}
	var nodes []node
	children := map[uint32]int{}
	for rows.Next() {
		var n node
		var parent *uint32
		if err := rows.Scan(&n.oid, &parent, &n.name, &n.schema, &n.relkind, &n.persistence, &n.relpages, &n.toast, &n.filenode, &n.am); err != nil {
			rows.Close()
			return Plan{}, err
		}
		if parent != nil {
			n.parent, n.hasParent = *parent, true
			children[*parent]++
		}
		nodes = append(nodes, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Plan{}, err
	}
	var leaves []node
	for _, n := range nodes {
		if n.persistence == "u" {
			return Plan{}, fmt.Errorf("%w: %s.%s is unlogged", ErrNotWarmable, n.schema, n.name)
		}
		if (n.relkind == "r" || n.relkind == "m") && children[n.oid] == 0 {
			if n.am != "heap" && n.am != "kingres_columnar" {
				return Plan{}, fmt.Errorf("%w: %s.%s has the access method %q", ErrNotWarmable, n.schema, n.name, n.am)
			}
			leaves = append(leaves, n)
		}
	}
	plan := Plan{Root: root}
	leafIDs := make([]uint32, 0, len(leaves))
	toastOf := map[uint32]uint32{}
	var toastIDs []uint32
	for _, l := range leaves {
		leafIDs = append(leafIDs, l.oid)
		if o.Toast && l.toast != 0 {
			toastOf[l.toast] = l.oid
			toastIDs = append(toastIDs, l.toast)
		}
	}
	heap := make([]Relation, 0, len(leaves))
	for _, l := range leaves {
		k := KindHeap
		if l.am == "kingres_columnar" {
			k = KindColumnar
		}
		heap = append(heap, Relation{OID: l.oid, Name: l.schema + "." + l.name, Kind: k, Filenode: l.filenode, Relpages: l.relpages})
	}
	var indexes, toast []Relation
	idxOwners := leafIDs
	if o.Toast && len(toastIDs) > 0 {
		tr, err := q.Query(ctx, sqlToast, toastIDs)
		if err != nil {
			return Plan{}, err
		}
		for tr.Next() {
			var oid, tt uint32
			var sch, name string
			var pages int64
			var fn uint32
			if err := tr.Scan(&oid, &tt, &sch, &name, &pages, &fn); err != nil {
				tr.Close()
				return Plan{}, err
			}
			toast = append(toast, Relation{OID: oid, Name: sch + "." + name, Kind: KindToast, Filenode: fn, Relpages: pages, Leaf: toastOf[oid]})
		}
		tr.Close()
		if err := tr.Err(); err != nil {
			return Plan{}, err
		}
		idxOwners = append(append([]uint32{}, leafIDs...), toastIDs...)
	}
	if o.Indexes && len(idxOwners) > 0 {
		ir, err := q.Query(ctx, sqlR2b, idxOwners)
		if err != nil {
			return Plan{}, err
		}
		for ir.Next() {
			var owner, oid uint32
			var name, sch string
			var pages int64
			var fn uint32
			if err := ir.Scan(&owner, &oid, &name, &sch, &pages, &fn); err != nil {
				ir.Close()
				return Plan{}, err
			}
			indexes = append(indexes, Relation{OID: oid, Name: sch + "." + name, Kind: KindIndex, Filenode: fn, Relpages: pages, Leaf: owner})
		}
		ir.Close()
		if err := ir.Err(); err != nil {
			return Plan{}, err
		}
	}
	// Indexes first (an index is read by every probe and is usually the smaller), then the heap, then the TOAST relation.
	plan.Relations = append(append(append(plan.Relations, indexes...), heap...), toast...)
	if o.MaxRelations > 0 && len(plan.Relations) > o.MaxRelations {
		return Plan{}, ErrTooManyRelations
	}
	plan.Signature = signature(plan.Relations)
	return plan, nil
}

func signature(rs []Relation) string {
	ids := make([]uint32, len(rs))
	for i, r := range rs {
		ids[i] = r.OID
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	h := md5.New() //nolint:gosec // see the import
	for _, id := range ids {
		fmt.Fprintf(h, "%d,", id)
	}
	return hex.EncodeToString(h.Sum(nil))
}

const sqlR3 = `WITH RECURSIVE up(oid) AS (
    SELECT $1::pg_catalog.oid
  UNION ALL
    SELECT i.inhparent FROM pg_catalog.pg_inherits i JOIN up ON i.inhrelid = up.oid WHERE NOT i.inhdetachpending)
SELECT EXISTS (SELECT 1 FROM up WHERE oid = $2::pg_catalog.oid)
   AND EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE oid = $1::pg_catalog.oid)`

// Attached is R3 for a leaf: the relation still exists and is still attached under the root (a partition whose detach has begun is not).
func Attached(ctx context.Context, q Querier, leaf, root uint32) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, sqlR3, leaf, root).Scan(&ok)
	return ok, err
}
