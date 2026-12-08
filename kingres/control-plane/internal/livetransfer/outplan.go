// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The source-side statements of an outgoing transfer and the choice of the group that publishes each table (design section 12). Nothing
// here talks to a server: the functions return the text that the prepare step runs on a group's primary, so that the text is tested
// without PostgreSQL. Every name goes through sqlx, and a literal through sqlx.QuoteLiteral.

// TableKind is how a table is stored in the cluster.
type TableKind string

const (
	KindHash      TableKind = "hash"      // distributed by hash: on every group
	KindReference TableKind = "reference" // a copy on every group
	KindSchema    TableKind = "schema"    // of a distributed schema: on its owner group
	KindLocal     TableKind = "local"     // an ordinary table on one group
)

// Table is a table that the transfer carries.
type Table struct {
	Schema, Name string
	Kind         TableKind
	// Group is the owner group of a table of a distributed schema and the group of a local table; it is ignored for the other kinds.
	Group int
}

// ErrPlan is the error of a plan that cannot be made.
var ErrPlan = errors.New("livetransfer: the publication plan cannot be made")

// PlacePublications says which tables each group publishes: a hash table on every group, a reference table only on the group that holds
// the map primary (mapGroup), so that the target does not receive one copy of every row per group, a table of a distributed schema or
// a local table on its own group. groups lists every group of the cluster. The result has an entry for every group (possibly empty), and
// the tables of one group are in the order of their names.
func PlacePublications(tables []Table, groups []int, mapGroup int) (map[int][]Table, error) {
	known := make(map[int]bool, len(groups))
	out := make(map[int][]Table, len(groups))
	for _, g := range groups {
		if known[g] {
			return nil, fmt.Errorf("%w: group %d is listed twice", ErrPlan, g)
		}
		known[g] = true
		out[g] = nil
	}
	if !known[mapGroup] {
		return nil, fmt.Errorf("%w: the map group %d is not a group of the cluster", ErrPlan, mapGroup)
	}
	seen := map[string]bool{}
	for _, t := range tables {
		key := t.Schema + "\x00" + t.Name
		if seen[key] {
			return nil, fmt.Errorf("%w: a table is listed twice", ErrPlan)
		}
		seen[key] = true
		switch t.Kind {
		case KindHash:
			for _, g := range groups {
				out[g] = append(out[g], t)
			}
		case KindReference:
			out[mapGroup] = append(out[mapGroup], t)
		case KindSchema, KindLocal:
			if !known[t.Group] {
				return nil, fmt.Errorf("%w: a table is on group %d, which is not a group of the cluster", ErrPlan, t.Group)
			}
			out[t.Group] = append(out[t.Group], t)
		default:
			return nil, fmt.Errorf("%w: unknown table kind %q", ErrPlan, t.Kind)
		}
	}
	for g := range out {
		ts := out[g]
		sort.Slice(ts, func(i, j int) bool {
			if ts[i].Schema != ts[j].Schema {
				return ts[i].Schema < ts[j].Schema
			}
			return ts[i].Name < ts[j].Name
		})
	}
	return out, nil
}

// Stmt is one statement and its parameters. A statement with parameters is run as a prepared one; a DDL statement carries its values
// as quoted literals, because DDL takes no parameters.
type Stmt struct {
	SQL  string
	Args []any
}

var scramRe = regexp.MustCompile(`^SCRAM-SHA-256\$[0-9]{1,6}:[A-Za-z0-9+/=]+\$[A-Za-z0-9+/=]+:[A-Za-z0-9+/=]+$`)

// RoleSpec is the replication role of a transfer on one group's primary.
type RoleSpec struct {
	ID int64
	// Role is the name of the role; empty is RoleName(ID) (generation 1). A name that is not a role of a transfer is refused.
	Role          string
	Database      string
	SCRAMVerifier string    // only the verifier of the password ever goes into a statement
	ConnLimit     int       // see ConnectionLimit
	ValidUntil    time.Time // the end of the transfer's longest life
	Tables        []Table   // what the role may read on this group
}

// ConnectionLimit is the CONNECTION LIMIT of the role: the walsender of each subscription and up to syncWorkers tablesync
// walsenders per group, counted for every group (a promoted standby of any group carries the role too).
func ConnectionLimit(groups, syncWorkers int) (int, error) {
	if groups < 1 || syncWorkers < 0 || groups > 4096 || syncWorkers > 64 {
		return 0, fmt.Errorf("%w: %d groups and %d sync workers", ErrPlan, groups, syncWorkers)
	}
	return groups * (1 + syncWorkers), nil
}

// CreateRole returns the statements that make the role on a primary: LOGIN REPLICATION with the verifier, a bounded number of
// connections and life, CONNECT on the database, USAGE on the schemas and SELECT on the published tables, and the setting that turns
// routing off for the role (the initial copy of the target reads local partitions only). No GRANT SET ON PARAMETER is made: the
// setting is applied at login at the level at which it was inserted.
func CreateRole(s RoleSpec) ([]Stmt, error) {
	role, err := RoleName(s.ID)
	if err != nil {
		return nil, err
	}
	if s.Role != "" {
		if !RoleOfTransfer(s.ID, s.Role) {
			return nil, fmt.Errorf("%w: not a role of this transfer", ErrPlan)
		}
		role = s.Role
	}
	if !scramRe.MatchString(s.SCRAMVerifier) {
		return nil, fmt.Errorf("%w: the password is not a SCRAM verifier", ErrPlan)
	}
	if s.ConnLimit < 1 || s.ValidUntil.IsZero() {
		return nil, fmt.Errorf("%w: a role needs a connection limit and an end of life", ErrPlan)
	}
	db, err := sqlx.NewIdent(s.Database)
	if err != nil {
		return nil, err
	}
	r := sqlx.MustIdent(role)
	pw, err := sqlx.QuoteLiteral(s.SCRAMVerifier)
	if err != nil {
		return nil, err
	}
	until, err := sqlx.QuoteLiteral(s.ValidUntil.UTC().Format("2006-01-02 15:04:05+00"))
	if err != nil {
		return nil, err
	}
	out := []Stmt{
		// One statement that makes the role or, when it is there already (a step that is run again, or a role that another run made with another password), sets the same
		// attributes and the password: a retry never stops at 42710 and the password of the role is always the one this run holds (review M1, M4).
		{SQL: fmt.Sprintf("DO $kr$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = %s) THEN CREATE ROLE %s LOGIN REPLICATION NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS CONNECTION LIMIT %d VALID UNTIL %s PASSWORD %s; ELSE ALTER ROLE %s LOGIN REPLICATION NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS CONNECTION LIMIT %d VALID UNTIL %s PASSWORD %s; END IF; END $kr$", mustLit(role), r, s.ConnLimit, until, pw, r, s.ConnLimit, until, pw)},
		{SQL: fmt.Sprintf("ALTER ROLE %s SET kingres_shard.enable_routing = off", r)},
		{SQL: fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", db, r)},
	}
	schemas := map[string]bool{}
	var names []string
	for _, t := range s.Tables {
		if !schemas[t.Schema] {
			schemas[t.Schema] = true
			names = append(names, t.Schema)
		}
	}
	sort.Strings(names)
	for _, sc := range names {
		id, err := sqlx.NewIdent(sc)
		if err != nil {
			return nil, err
		}
		out = append(out, Stmt{SQL: fmt.Sprintf("GRANT USAGE ON SCHEMA %s TO %s", id, r)})
	}
	if len(s.Tables) > 0 {
		list, err := tableList(s.Tables)
		if err != nil {
			return nil, err
		}
		out = append(out, Stmt{SQL: fmt.Sprintf("GRANT SELECT ON TABLE %s TO %s", list, r)})
	}
	return out, nil
}

func tableList(ts []Table) (string, error) {
	parts := make([]string, 0, len(ts))
	for _, t := range ts {
		q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
		if err != nil {
			return "", err
		}
		parts = append(parts, q.String())
	}
	return strings.Join(parts, ", "), nil
}

// CreatePublication is the publication of one group. It publishes insert, update and delete and never truncate (a truncate of a
// distributed table runs on every group and the streams of the groups are not ordered with each other), and it publishes through the
// root of a partitioned table so that the target sees the root's name.
func CreatePublication(id int64, tables []Table) (Stmt, error) {
	name, err := PublicationName(id)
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
	return Stmt{SQL: fmt.Sprintf("CREATE PUBLICATION %s FOR TABLE %s WITH (publish = 'insert, update, delete', publish_via_partition_root = true)", sqlx.MustIdent(name), list)}, nil
}

// CreateSlot makes the logical slot of one group. The fifth argument of pg_create_logical_replication_slot (failover) exists from
// PostgreSQL 17, so it is passed only when the group's major is 17 or later and the failover setting asks for it; a major below 17 with
// failover requested is an error and not a silent downgrade.
func CreateSlot(id int64, group, major int, failover bool) (Stmt, error) {
	slot, err := SlotName(id, group)
	if err != nil {
		return Stmt{}, err
	}
	if failover && major < 17 {
		return Stmt{}, fmt.Errorf("%w: failover slots need PostgreSQL 17 or later", ErrPlan)
	}
	if major >= 17 {
		return Stmt{SQL: "SELECT pg_create_logical_replication_slot($1, 'pgoutput', false, false, $2)", Args: []any{slot, failover}}, nil
	}
	return Stmt{SQL: "SELECT pg_create_logical_replication_slot($1, 'pgoutput', false)", Args: []any{slot}}, nil
}

// DropSlot ends the walsender that holds a slot and drops the slot. The slot name is a parameter, so the same statement serves the main
// slot and a tablesync slot found by the abandon.
func DropSlot(slot string) []Stmt {
	return []Stmt{
		{SQL: "SELECT pg_terminate_backend(active_pid) FROM pg_replication_slots WHERE slot_name = $1 AND active_pid IS NOT NULL", Args: []any{slot}},
		{SQL: "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = $1", Args: []any{slot}},
	}
}

// DisableRole is the first step of an abandon on the groups: the role can no longer log in and its sessions end, so that no worker of
// the target can reconnect or make a new tablesync slot. A DROP ROLE does not end sessions, so this comes first.
func DisableRole(id int64) ([]Stmt, error) {
	role, err := RoleName(id)
	if err != nil {
		return nil, err
	}
	// the same guarded statements as for a named role: a repeated abandon meets a role that an earlier one dropped
	return DisableRoleNamed(id, role)
}

// DropObjects removes the publication and the role at the end of an abandon, when the slots are gone and the role has no session.
func DropObjects(id int64, database string) ([]Stmt, error) {
	pub, err := PublicationName(id)
	if err != nil {
		return nil, err
	}
	role, err := RoleName(id)
	if err != nil {
		return nil, err
	}
	// The role goes the guarded way: a repeated abandon (for example one with the target gone after one that could not reach the target) meets a role that the first
	// one dropped, and the revoke and the drop of a role that does not exist are errors.
	drop, err := DropRoleSafe(id, role, database)
	if err != nil {
		return nil, err
	}
	return append([]Stmt{{SQL: fmt.Sprintf("DROP PUBLICATION IF EXISTS %s", sqlx.MustIdent(pub))}}, drop...), nil
}

// DisableRoleNamed is DisableRole for one named role of the transfer (any generation).
func DisableRoleNamed(id int64, role string) ([]Stmt, error) {
	if !RoleOfTransfer(id, role) {
		return nil, fmt.Errorf("%w: not a role of this transfer", ErrPlan)
	}
	return []Stmt{
		{SQL: fmt.Sprintf("DO $kr$ BEGIN IF EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = %s) THEN ALTER ROLE %s NOLOGIN PASSWORD NULL; END IF; END $kr$", mustLit(role), sqlx.MustIdent(role))},
		{SQL: "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = $1", Args: []any{role}},
	}, nil
}

// DropRoleSafe removes one named role of the transfer and what it holds, and does nothing when the role is not there (a rotation that dropped it already, or a
// role that was never made): the revoke and the drop of a role that does not exist are errors, and an abandon must not stop at one.
func DropRoleSafe(id int64, role, database string) ([]Stmt, error) {
	if !RoleOfTransfer(id, role) {
		return nil, fmt.Errorf("%w: not a role of this transfer", ErrPlan)
	}
	db, err := sqlx.NewIdent(database)
	if err != nil {
		return nil, err
	}
	if strings.Contains(database, "$kr$") {
		return nil, fmt.Errorf("%w: the database name cannot be written", ErrPlan)
	}
	r := sqlx.MustIdent(role)
	return []Stmt{{SQL: fmt.Sprintf("DO $kr$ BEGIN IF EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = %s) THEN REVOKE ALL ON DATABASE %s FROM %s; DROP OWNED BY %s; DROP ROLE %s; END IF; END $kr$",
		mustLit(role), db, r, r, r)}}, nil
}

func mustLit(s string) string {
	l, err := sqlx.QuoteLiteral(s)
	if err != nil {
		panic(err) // the names that reach here are checked by ValidRoleName
	}
	return strings.TrimSpace(l)
}
