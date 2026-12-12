// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdckeeper

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// Nodes is what the guard operations need of the cluster. A server is a node that holds data of the mirror's database (a primary of a shard group, or the map group's).
type Nodes interface {
	// Servers lists the servers that hold data of the database now.
	Servers(ctx context.Context, database string) ([]string, error)
	// Observe reads the guard of a mirror on one server (cdcguard.Observe on a connection of that server, in the database).
	Observe(ctx context.Context, database, server string, mirrorID int64, tables []cdcguard.Table) (cdcguard.Obs, error)
	// Router runs the statements once, in order, as the service role through the router (which propagates them to every node that holds the table).
	Router(ctx context.Context, database string, stmts []string) error
	// Exec runs the statements, in order, in one transaction on the server itself with the router off (SET LOCAL kingres_shard.enable_routing = off), as the service role.
	Exec(ctx context.Context, database, server string, stmts []string) error
}

// GuardTable is a mirrored table with its kind, as the guard needs it.
type GuardTable struct {
	Table cdcguard.Table
	Kind  cdcguard.TableKind
}

// TablesOf turns the records of a mirror into guard tables. A table that was excluded or released has no guard.
func TablesOf(recs []cdcstore.TableRecord) []GuardTable {
	var out []GuardTable
	for _, r := range recs {
		if r.State == "excluded" || r.State == "released" {
			continue
		}
		kind := cdcguard.TableKind(r.Kind)
		switch kind {
		case cdcguard.KindLocal, cdcguard.KindReference, cdcguard.KindDistributed:
		default: // a schema-wide row ("schema") is made of distributed tables
			kind = cdcguard.KindDistributed
		}
		out = append(out, GuardTable{Table: cdcguard.Table{Schema: r.TargetSchema, Name: r.TargetTable, Reference: kind == cdcguard.KindReference}, Kind: kind})
	}
	return out
}

func plain(ts []GuardTable) []cdcguard.Table {
	out := make([]cdcguard.Table, len(ts))
	for i, t := range ts {
		out[i] = t.Table
	}
	return out
}

// SelectToOf are the roles that may read the mirrored tables: the options' selectTo list, else the requesting role (design section 6).
func SelectToOf(m cdcstore.Mirror) []string {
	var opts struct {
		SelectTo []string `json:"selectTo"`
	}
	_ = json.Unmarshal(m.Options, &opts)
	if len(opts.SelectTo) > 0 {
		return opts.SelectTo
	}
	if m.CreatedBy != "" {
		return []string{m.CreatedBy}
	}
	return nil
}

// SpecOf is the guard specification of a mirror.
func SpecOf(m cdcstore.Mirror, serviceRole string) cdcguard.Spec {
	return cdcguard.Spec{MirrorID: m.ID, ServiceRole: serviceRole, SelectTo: SelectToOf(m)}
}

// AllSteps are the steps of the whole guard of a mirror: the setup, then the steps of every table.
func AllSteps(spec cdcguard.Spec, tables []GuardTable) ([]cdcguard.Step, error) {
	steps, err := cdcguard.SetupSteps(spec)
	if err != nil {
		return nil, err
	}
	for _, t := range tables {
		ts, err := cdcguard.TableSteps(spec, t.Table, t.Kind)
		if err != nil {
			return nil, err
		}
		steps = append(steps, ts...)
	}
	return steps, nil
}

func sqls(steps []cdcguard.Step) []string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.SQL
	}
	return out
}

// Repair makes the guard again, as the statements are idempotent: the router steps once, the node steps on every server that holds the database. The setup steps (the roles,
// the function) run on every server too, so that a server that lost them has them again. It stops at the first failure.
func Repair(ctx context.Context, n Nodes, m cdcstore.Mirror, serviceRole string, tables []GuardTable) error {
	steps, err := AllSteps(SpecOf(m, serviceRole), tables)
	if err != nil {
		return err
	}
	var router, node []cdcguard.Step
	for _, s := range steps {
		if s.Scope == cdcguard.ScopeEachNode {
			node = append(node, s)
		} else {
			router = append(router, s)
		}
	}
	servers, err := n.Servers(ctx, m.Database)
	if err != nil {
		return fmt.Errorf("the servers of the database: %w", err)
	}
	// The roles, the schema and the function are objects of each server's instance: the router does not carry a role to the other servers, and an ALTER ... OWNER of a table
	// that it does carry fails there when the role is missing. They are made on every server first (trial of the end-to-end run), then the router steps run.
	setup, err := cdcguard.SetupSteps(SpecOf(m, serviceRole))
	if err != nil {
		return err
	}
	for _, srv := range servers {
		if err := n.Exec(ctx, m.Database, srv, sqls(setup)); err != nil {
			return fmt.Errorf("the guard setup on %s: %w", srv, err)
		}
	}
	if len(router) > 0 {
		if err := n.Router(ctx, m.Database, sqls(router)); err != nil {
			return fmt.Errorf("the guard through the router: %w", err)
		}
	}
	for _, srv := range servers {
		if err := n.Exec(ctx, m.Database, srv, sqls(node)); err != nil {
			return fmt.Errorf("the guard on %s: %w", srv, err)
		}
	}
	return nil
}

// EnsureServer makes the guard of a mirror on one server, before a bucket can be moved to it (design section 22, "Server add"): the setup steps (roles, schema, function) and the
// steps that run on every node for the tables the server already has. It does nothing for a mirror that has no table yet, and it is idempotent.
func EnsureServer(ctx context.Context, n Nodes, m cdcstore.Mirror, serviceRole, server string, tables []GuardTable) error {
	if len(tables) == 0 {
		return nil
	}
	spec := SpecOf(m, serviceRole)
	obs, err := n.Observe(ctx, m.Database, server, m.ID, plain(tables))
	if err != nil {
		return fmt.Errorf("reading the guard on %s: %w", server, err)
	}
	have := map[string]bool{}
	for _, t := range obs.Tables {
		if t.Exists {
			have[t.Table.Schema+"."+t.Table.Name] = true
		}
	}
	steps, err := cdcguard.SetupSteps(spec)
	if err != nil {
		return err
	}
	for _, t := range tables {
		if !have[t.Table.Schema+"."+t.Table.Name] {
			continue
		}
		ts, err := cdcguard.TableSteps(spec, t.Table, t.Kind)
		if err != nil {
			return err
		}
		for _, s := range ts {
			if s.Scope == cdcguard.ScopeEachNode {
				steps = append(steps, s)
			}
		}
	}
	if err := n.Exec(ctx, m.Database, server, sqls(steps)); err != nil {
		return fmt.Errorf("making the guard on %s: %w", server, err)
	}
	return nil
}

// RepairableCodes are the findings that a repair makes good: a missing or wrong trigger, function, role or privilege. A table that is gone or has another OID is not repairable
// (the mirror is stopped and the table is copied again).
func Repairable(f cdcguard.Finding) bool {
	switch f.Code {
	case cdcguard.FOIDChanged, cdcguard.FTableMissing:
		return false
	}
	return true
}
