// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The plan of a manual run (design sections 7, 9 and 13): which policies and tables are warmed, on which instances, within which budget. It is made when the
// run is started, so that the refusals of the start (no target, a database that is off, an extension that is missing or untrusted, a one-off table that
// does not fit) are answered by the call that asked, and it is stored as the items of the run (warm_run_item.cursor), so that the task only has to work.

// RunTable names a table of a run.
type RunTable struct {
	Database string `json:"database"`
	Schema   string `json:"schema"`
	Table    string `json:"table"`
}

// RunRequest is the body of startWarmupRun (schema WarmupRunRequest).
type RunRequest struct {
	PolicyIDs []int64    `json:"policyIds"`
	Tables    []RunTable `json:"tables"`
	ServerIDs []string   `json:"serverIds"`
	Force     bool       `json:"force"`
}

// Validate checks the shape of the request.
func (r RunRequest) Validate() []problem.FieldError {
	var errs []problem.FieldError
	if len(r.PolicyIDs) > 10000 {
		errs = append(errs, problem.FieldError{Field: "/policyIds", Message: "at most 10000 policies", Code: "out_of_range"})
	}
	if len(r.Tables) > 1000 {
		errs = append(errs, problem.FieldError{Field: "/tables", Message: "at most 1000 tables", Code: "out_of_range"})
	}
	for i, t := range r.Tables {
		if t.Database == "" || t.Schema == "" || t.Table == "" {
			errs = append(errs, problem.FieldError{Field: fmt.Sprintf("/tables/%d", i), Message: "needs database, schema and table", Code: "required"})
		}
	}
	return errs
}

// RunScope is what is stored of the request (warm_run.scope).
type RunScope struct {
	Policies []int64    `json:"policies"`
	Servers  []string   `json:"servers"`
	Tables   []RunTable `json:"tables"`
	Force    bool       `json:"force"`
}

// ItemState is the stored state of the part of a run on one instance (warm_run_item.cursor): where the instance is (its port, role and group, from the
// inspect of the plan) and the policies still to warm, with their cursors.
type ItemState struct {
	Port    int       `json:"port"`
	Role    string    `json:"role"`
	Group   int       `json:"group"`
	Pending []Pending `json:"pending"`
}

// ItemPlan is one instance of a planned run.
type ItemPlan struct {
	ServerID   string
	InstanceID int
	State      ItemState
	// Skipped carries the code of an instance that has nothing to do and the reason (an unreachable instance): the item is stored as skipped.
	Skipped string
}

// PlannedRun is the plan of a run.
type PlannedRun struct {
	Scope RunScope
	Items []ItemPlan
}

type target struct {
	id       int64 // negative for a one-off table
	db       string
	schema   string
	table    string
	opts     PolicyOptions
	oneOff   bool
	standbys *bool
}

func (t target) ref() wire.WarmPolicyRef {
	n := 0
	if t.opts.NewestPartitions != nil {
		n = *t.opts.NewestPartitions
	}
	return wire.WarmPolicyRef{PolicyID: t.id, Schema: t.schema, Table: t.table, Options: wire.WarmOptions{Indexes: t.opts.Indexes, Toast: t.opts.Toast, NewestPartitions: n}}
}

// targets resolves the request to policies and one-off tables, in a fixed order (policy ids ascending, then the tables as given).
func (c *Core) targets(ctx context.Context, req RunRequest) ([]target, error) {
	var out []target
	seen := map[int64]bool{}
	err := c.Run(ctx, func(tx pgx.Tx) error {
		read := func(where string, args ...any) error {
			rows, err := tx.Query(ctx, `SELECT p.id, p.database_name, p.schema_name, p.table_name, p.enabled, p.warm_indexes, p.warm_toast, p.newest_partitions, p.priority, p.target_percent, p.warm_standbys, p.binding
				FROM kingres_cp.warm_policy p `+where+` ORDER BY p.id`, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var t target
				var binding string
				if err := rows.Scan(&t.id, &t.db, &t.schema, &t.table, &t.opts.Enabled, &t.opts.Indexes, &t.opts.Toast, &t.opts.NewestPartitions, &t.opts.Priority, &t.opts.TargetPercent, &t.standbys, &binding); err != nil {
					return err
				}
				t.opts.Standbys = t.standbys
				if seen[t.id] {
					continue
				}
				seen[t.id] = true
				if binding != "ok" {
					return problem.New(problem.WarmupNoTarget, fmt.Sprintf("The policy of %s.%s.%s belongs to a table that is missing or changed; adopt or delete it first.", t.db, t.schema, t.table))
				}
				out = append(out, t)
			}
			return rows.Err()
		}
		switch {
		case req.PolicyIDs == nil && req.Tables == nil:
			// Every enabled policy of a database that is switched on.
			return read(`JOIN kingres_cp.warm_database d ON d.database_name = p.database_name AND d.enabled WHERE p.enabled AND p.binding = 'ok'`)
		}
		if len(req.PolicyIDs) > 0 {
			var found []int64
			rows, err := tx.Query(ctx, `SELECT id FROM kingres_cp.warm_policy WHERE id = ANY ($1::pg_catalog.int8[])`, req.PolicyIDs)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				found = append(found, id)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if len(found) != len(uniqueIDs(req.PolicyIDs)) {
				return problem.New(problem.NotFound, "A policy of the request does not exist.")
			}
			if err := read(`WHERE p.id = ANY ($1::pg_catalog.int8[])`, req.PolicyIDs); err != nil {
				return err
			}
		}
		for _, tb := range req.Tables {
			n := len(out)
			if err := read(`WHERE p.database_name = $1 AND p.schema_name = $2 AND p.table_name = $3`, tb.Database, tb.Schema, tb.Table); err != nil {
				return err
			}
			if len(out) == n && !hasTable(out, tb) {
				if systemSchema(tb.Schema) {
					return problem.New(problem.TableNotWarmable, "A table of a system schema is never warmed.")
				}
				out = append(out, target{id: -int64(countOneOffs(out) + 1), db: tb.Database, schema: tb.Schema, table: tb.Table, opts: defaultOptions(), oneOff: true})
			}
		}
		return nil
	})
	return out, err
}

func uniqueIDs(ids []int64) []int64 {
	m := map[int64]bool{}
	var out []int64
	for _, id := range ids {
		if !m[id] {
			m[id] = true
			out = append(out, id)
		}
	}
	return out
}

func hasTable(ts []target, tb RunTable) bool {
	for _, t := range ts {
		if t.db == tb.Database && t.schema == tb.Schema && t.table == tb.Table {
			return true
		}
	}
	return false
}

func countOneOffs(ts []target) int {
	n := 0
	for _, t := range ts {
		if t.oneOff {
			n++
		}
	}
	return n
}

// AnySyncApplyDatabase says whether a database of the cluster has the durability syncApply: the commits of such a database wait for the replay of the
// standbys, so a chunk on a standby delays them (M28). The rule is read for the cluster, not per group: a database is held by every group.
func (c *Core) AnySyncApplyDatabase(ctx context.Context) (bool, error) {
	var any bool
	err := c.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.database_setting WHERE durability = 'syncApply')`).Scan(&any)
	})
	return any, err
}

// PlanRun resolves the request and plans the run on every instance. Refusals: warmup_no_target, warmup_database_off, extension_missing,
// extension_untrusted, table_not_warmable and newest_not_supported for a one-off table, and warm_budget_exceeded for a one-off table that does not fit.
func (c *Core) PlanRun(ctx context.Context, insp Inspector, req RunRequest, s Settings) (PlannedRun, error) {
	if errs := req.Validate(); len(errs) > 0 {
		return PlannedRun{}, problem.Validation("The run is invalid.", errs...)
	}
	ts, err := c.targets(ctx, req)
	if err != nil {
		return PlannedRun{}, err
	}
	if len(ts) == 0 {
		return PlannedRun{}, problem.New(problem.WarmupNoTarget, "There is nothing to warm: no enabled policy of a database that is switched on, and no table named.")
	}
	dbs := map[string]bool{}
	for _, t := range ts {
		if !dbs[t.db] {
			dbs[t.db] = true
			if err := c.requireDatabaseOn(ctx, t.db); err != nil {
				return PlannedRun{}, err
			}
		}
	}
	oneOffs := countOneOffs(ts) > 0
	var refs []wire.WarmDatabaseRef
	idx := map[string]int{}
	for _, t := range ts {
		i, ok := idx[t.db]
		if !ok {
			i = len(refs)
			idx[t.db] = i
			refs = append(refs, wire.WarmDatabaseRef{Name: t.db})
		}
		refs[i].Policies = append(refs[i].Policies, t.ref())
	}
	servers, err := insp.Inspect(ctx, wire.WarmInspectRequest{Databases: refs, Exact: oneOffs, MaxRelations: s.Limits.MaxRelationsPerPolicy})
	if err != nil {
		return PlannedRun{}, UnreadableProblem()
	}
	if len(req.ServerIDs) > 0 {
		keep := map[string]bool{}
		for _, id := range req.ServerIDs {
			keep[id] = true
		}
		var kept []ServerInspect
		for _, sv := range servers {
			if keep[sv.ServerID] {
				kept = append(kept, sv)
			}
		}
		servers = kept
	}
	if err := c.refuseUntrusted(servers, ts); err != nil {
		return PlannedRun{}, err
	}
	figs, err := c.figures(ctx, servers, s)
	if err != nil {
		return PlannedRun{}, err
	}
	figure := map[Key]InstanceFigures{}
	for _, f := range figs {
		figure[Key{f.ServerID, f.InstanceID}] = f
	}
	syncApply, err := c.AnySyncApplyDatabase(ctx)
	if err != nil {
		return PlannedRun{}, err
	}
	if oneOffs {
		// A one-off table counts as a policy of the lowest priority on every instance: what the stored policies need plus its size must fit the budget.
		others, _, err := c.demands(ctx, 0)
		if err != nil {
			return PlannedRun{}, err
		}
		if rows, refused := Evaluate(figs, others, map[Key]int64{}, oneOffSizes(servers, ts)); refused {
			return PlannedRun{}, budgetProblem(rows)
		}
	}
	byID := map[int64]target{}
	for _, t := range ts {
		byID[t.id] = t
	}
	plan := PlannedRun{Scope: RunScope{Policies: req.PolicyIDs, Servers: req.ServerIDs, Tables: req.Tables, Force: req.Force}}
	if plan.Scope.Policies == nil {
		plan.Scope.Policies = []int64{}
	}
	if plan.Scope.Servers == nil {
		plan.Scope.Servers = []string{}
	}
	if plan.Scope.Tables == nil {
		plan.Scope.Tables = []RunTable{}
	}
	for _, sv := range servers {
		for _, in := range sv.Instances {
			if in.Error != "" {
				plan.Items = append(plan.Items, ItemPlan{ServerID: sv.ServerID, InstanceID: in.InstanceID, State: ItemState{Port: in.Port, Role: in.Role, Group: in.Group}, Skipped: "instance_unreachable"})
				continue
			}
			var sizes []PolicySize
			states := map[int64]wire.WarmPolicyState{}
			for _, p := range in.Policies {
				states[p.PolicyID] = p
			}
			applicable := func(t target) bool { return in.Role != "standby" || standbyWanted(s, syncApply, t) }
			st := ItemState{Port: in.Port, Role: in.Role, Group: in.Group}
			for _, t := range ts {
				p, ok := states[t.id]
				if !ok || p.State == "absent" || !applicable(t) {
					continue
				}
				if p.State == "failed" {
					// The code of the policy on this instance: the other policies of the instance are still warmed.
					st.Pending = append(st.Pending, pendingOf(t, p.Code))
					continue
				}
				sizes = append(sizes, PolicySize{PolicyID: t.id, Priority: t.opts.Priority, Bytes: p.ExpectedBytes})
			}
			inSel, _ := Select(figure[Key{sv.ServerID, in.InstanceID}].BudgetBytes(), sizes)
			for _, id := range inSel {
				st.Pending = append(st.Pending, pendingOf(byID[id], ""))
			}
			if len(st.Pending) == 0 {
				continue
			}
			// The order of priority: the budget's selection is by priority, and the failed ones go to the end of the list (they are not sent).
			sortPending(st.Pending, byID)
			plan.Items = append(plan.Items, ItemPlan{ServerID: sv.ServerID, InstanceID: in.InstanceID, State: st})
		}
	}
	if len(plan.Items) == 0 {
		return PlannedRun{}, problem.New(problem.WarmupNoTarget, "There is nothing to warm on the servers asked: the tables are absent there, over the budget, or not for standbys.")
	}
	return plan, nil
}

func pendingOf(t target, code string) Pending {
	r := t.ref()
	return Pending{ID: t.id, Database: t.db, Schema: t.schema, Table: t.table, Options: r.Options, Code: code}
}

// sortPending orders the list by priority (highest first, then id), a one-off table last.
func sortPending(ps []Pending, byID map[int64]target) {
	sort.SliceStable(ps, func(i, j int) bool {
		a, b := byID[ps[i].ID], byID[ps[j].ID]
		if a.oneOff != b.oneOff {
			return !a.oneOff
		}
		if a.opts.Priority != b.opts.Priority {
			return a.opts.Priority > b.opts.Priority
		}
		return a.id < b.id
	})
}

// oneOffSizes are the sizes of the one-off tables per instance (the figures of a refusal).
func oneOffSizes(servers []ServerInspect, ts []target) map[Key]int64 {
	one := map[int64]bool{}
	for _, t := range ts {
		if t.oneOff {
			one[t.id] = true
		}
	}
	out := map[Key]int64{}
	for _, sv := range servers {
		for _, in := range sv.Instances {
			for _, p := range in.Policies {
				if one[p.PolicyID] && p.State == "ok" {
					out[Key{sv.ServerID, in.InstanceID}] += p.ExpectedBytes
				}
			}
		}
	}
	return out
}

// refuseUntrusted refuses the start when an extension of Warm-up is missing or untrusted on an instance for a table of the run, and a one-off table that
// cannot be warmed with the reason; a stored policy that cannot be warmed on an instance is a failed part of that instance, not a refusal.
func (c *Core) refuseUntrusted(servers []ServerInspect, ts []target) error {
	byID := map[int64]target{}
	for _, t := range ts {
		byID[t.id] = t
	}
	for _, sv := range servers {
		for _, in := range sv.Instances {
			for _, p := range in.Policies {
				if p.State != "failed" {
					continue
				}
				switch p.Code {
				case "extension_missing":
					return problem.New(problem.ExtensionMissing, fmt.Sprintf("Server %s, database %s: %s", sv.ServerID, p.Database, p.Reason))
				case "extension_untrusted":
					return problem.New(problem.ExtensionUntrusted, fmt.Sprintf("Server %s, database %s: %s", sv.ServerID, p.Database, p.Reason))
				}
				if byID[p.PolicyID].oneOff {
					switch p.Code {
					case "table_not_warmable", "too_many_relations":
						return problem.New(problem.TableNotWarmable, "Server "+sv.ServerID+": "+p.Reason)
					case "newest_not_supported":
						return problem.New(problem.NewestNotSupported, "The table is not range-partitioned on one column of a type whose order is known.")
					}
				}
			}
		}
	}
	return nil
}

// JSON is the stored form of an item's state.
func (s ItemState) JSON() []byte {
	b, _ := json.Marshal(s)
	return b
}

// ParseItemState reads the stored state of an item.
func ParseItemState(raw []byte) (ItemState, error) {
	var s ItemState
	if len(raw) == 0 {
		return s, nil
	}
	err := json.Unmarshal(raw, &s)
	return s, err
}

// RoleOrder is the order of the instances on a server (design section 12): standbys first, then the primaries, the map group last.
func RoleOrder(role string, group int) int {
	switch {
	case role == "standby":
		return 0
	case group == 0:
		return 2
	}
	return 1
}

// standbyWanted says whether a policy is warmed on a standby: the policy's own choice, else keeper.warmStandbys; never when a database of the cluster has
// the durability syncApply (M28: a chunk on such a standby delays the replay that its commits wait for), unless keeper.warmSyncApplyStandbys says so.
func standbyWanted(s Settings, syncApply bool, t target) bool {
	want := s.Keeper.WarmStandbys
	if t.standbys != nil {
		want = *t.standbys
	}
	if want && syncApply && !s.Keeper.WarmSyncApplyStandbys {
		return false
	}
	return want
}
