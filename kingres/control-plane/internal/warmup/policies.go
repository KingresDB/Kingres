// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The writes of a warm policy (design sections 5 and 7, step 7): putWarmPolicy, previewWarmPolicy and adoptWarmPolicy. They ask every server for what it
// has (inspect, exact sizes), bind the policy to the identity of the table on the anchor (the primary of the map group), and refuse a selection that does
// not fit the budget of an instance (rule 7). Nothing is created in the database of the table.

// ServerInspect is the answer of one server.
type ServerInspect struct {
	ServerID  string
	Instances []wire.WarmInstanceInspect
	// Memory is the memory of the server and its instances (only when the request asked for it).
	Memory *wire.WarmServerMemory
}

// Inspector asks every server of the cluster to inspect its instances (the leader's call to /warmup/inspect, the local server directly).
type Inspector interface {
	Inspect(ctx context.Context, req wire.WarmInspectRequest) ([]ServerInspect, error)
}

// PolicyRequest is the body of putWarmPolicy and previewWarmPolicy.
type PolicyRequest struct {
	Options  *PolicyOptions `json:"options"`
	Revision *int64         `json:"revision"`
	// Given names the members of "options" that the body carried (nil: Options is complete as it stands, a request made in code). A member that is not
	// given keeps the STORED value of an existing policy and the default of a new one (review of pull request #93).
	Given map[string]bool `json:"-"`
}

// AdoptRequest is the body of adoptWarmPolicy: the identity of the table that the page showed.
type AdoptRequest struct {
	ExpectedTableOID    int64 `json:"expectedTableOid"`
	ExpectedDatabaseOID int64 `json:"expectedDatabaseOid"`
}

// PreviewInstance is one line of the preview (schema WarmPolicyPreview).
type PreviewInstance struct {
	ServerID    string `json:"serverId"`
	InstanceID  int    `json:"instanceId"`
	Relations   int    `json:"relations"`
	Bytes       int64  `json:"bytes"`
	Exact       bool   `json:"exact"`
	BudgetBytes int64  `json:"budgetBytes"`
	UsedBytes   int64  `json:"usedBytes"`
	LeftBytes   int64  `json:"leftBytes"`
}

// Preview is the answer of previewWarmPolicy.
type Preview struct {
	Fits      bool              `json:"fits"`
	Instances []PreviewInstance `json:"instances"`
}

// defaultOptions are the options of a new policy.
func defaultOptions() PolicyOptions {
	return PolicyOptions{Enabled: true, Indexes: true, Priority: 100, TargetPercent: 95}
}

// Validate checks the ranges of the options.
func (o PolicyOptions) Validate() []problem.FieldError {
	var errs []problem.FieldError
	if o.Priority < 1 || o.Priority > 1000 {
		errs = append(errs, problem.FieldError{Field: "/options/priority", Message: "must be 1 to 1000", Code: "out_of_range"})
	}
	if o.TargetPercent < 50 || o.TargetPercent > 100 {
		errs = append(errs, problem.FieldError{Field: "/options/targetPercent", Message: "must be 50 to 100", Code: "out_of_range"})
	}
	if o.NewestPartitions != nil && (*o.NewestPartitions < 1 || *o.NewestPartitions > 100000) {
		errs = append(errs, problem.FieldError{Field: "/options/newestPartitions", Message: "must be 1 to 100000", Code: "out_of_range"})
	}
	return errs
}

// anchorOf finds the anchor instance: the primary of the map group.
func anchorOf(servers []ServerInspect) (server string, in wire.WarmInstanceInspect, ok bool) {
	for _, s := range servers {
		for _, i := range s.Instances {
			if i.Role == "primary" && i.Group == 0 && i.Error == "" {
				return s.ServerID, i, true
			}
		}
	}
	return "", wire.WarmInstanceInspect{}, false
}

func stateOf(i wire.WarmInstanceInspect) (wire.WarmPolicyState, bool) {
	if len(i.Policies) == 0 {
		return wire.WarmPolicyState{}, false
	}
	return i.Policies[0], true
}

// acceptance maps the answers of the instances for the candidate table to the problem of the first one that refuses it (table_not_warmable,
// newest_not_supported, extension_missing, extension_untrusted), and says whether the table is on the anchor.
func acceptance(servers []ServerInspect) (anchor wire.WarmPolicyState, err error) {
	_, ai, ok := anchorOf(servers)
	if !ok {
		return anchor, problem.New(problem.ServiceUnavailable, "The primary of the map group could not be read; try again.").WithRetryAfter(5)
	}
	for _, s := range servers {
		for _, i := range s.Instances {
			p, has := stateOf(i)
			if !has || p.State != "failed" {
				continue
			}
			switch p.Code {
			case "table_not_warmable":
				return anchor, problem.New(problem.TableNotWarmable, "Server "+s.ServerID+": "+p.Reason)
			case "newest_not_supported":
				return anchor, problem.New(problem.NewestNotSupported, "The table is not range-partitioned on one column of a type whose order is known.")
			case "extension_missing":
				return anchor, problem.New(problem.ExtensionMissing, "Server "+s.ServerID+": an extension of Warm-up is missing; switch the database off and on again.")
			case "extension_untrusted":
				return anchor, problem.New(problem.ExtensionUntrusted, "Server "+s.ServerID+": "+p.Reason)
			}
			return anchor, problem.New(problem.ServiceUnavailable, "Server "+s.ServerID+" could not read the table; try again.").WithRetryAfter(5)
		}
	}
	a, _ := stateOf(ai)
	if a.State == "absent" || a.State == "" {
		return anchor, problem.New(problem.NotFound, "The table does not exist.")
	}
	return a, nil
}

func unitBytes(setting, unit string) int64 {
	n, err := strconv.ParseInt(setting, 10, 64)
	if err != nil {
		return 0
	}
	mult := int64(1)
	if u := strings.TrimSpace(unit); u != "" {
		d := strings.TrimRight(u, "kMGTBb")
		var base int64 = 1
		if d != "" {
			if b, err := strconv.ParseInt(d, 10, 64); err == nil {
				base = b
			}
		}
		switch {
		case strings.HasSuffix(u, "kB"):
			mult = base * 1024
		case strings.HasSuffix(u, "MB"):
			mult = base * 1024 * 1024
		case strings.HasSuffix(u, "GB"):
			mult = base * 1024 * 1024 * 1024
		default:
			mult = base
		}
	}
	return n * mult
}

// figures reads the running shared_buffers and the budget percent of every instance.
func (c *Core) figures(ctx context.Context, servers []ServerInspect, s Settings) ([]InstanceFigures, error) {
	over := map[string]int{}
	ov, err := c.ServerSettings(ctx)
	if err != nil {
		return nil, err
	}
	for _, o := range ov {
		if o.BudgetPercent != nil {
			over[o.ServerID] = *o.BudgetPercent
		}
	}
	var out []InstanceFigures
	for _, sv := range servers {
		for _, i := range sv.Instances {
			if i.Error != "" {
				continue
			}
			sb := i.Settings["shared_buffers"]
			pct := s.Budget.BudgetPercent
			if p, ok := over[sv.ServerID]; ok {
				pct = p
			}
			out = append(out, InstanceFigures{ServerID: sv.ServerID, InstanceID: i.InstanceID, Role: i.Role, SharedBuffersBytes: unitBytes(sb.Setting, sb.Unit), BudgetPercent: pct})
		}
	}
	return out, nil
}

// demands reads what the other policies were last seen to need on each instance, and what this one had.
func (c *Core) demands(ctx context.Context, policyID int64) (others, old map[Key]int64, err error) {
	others, old = map[Key]int64{}, map[Key]int64{}
	err = c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.policy_id, o.server_id, o.instance_id, o.expected_bytes FROM kingres_cp.warm_observed o JOIN kingres_cp.warm_policy p ON p.id = o.policy_id
			WHERE p.enabled AND o.state NOT IN ('absent', 'off', 'tableMissing', 'tableChanged')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var k Key
			var b int64
			if err := rows.Scan(&id, &k.ServerID, &k.InstanceID, &b); err != nil {
				return err
			}
			if id == policyID {
				old[k] += b
			} else {
				others[k] += b
			}
		}
		return rows.Err()
	})
	return others, old, err
}

func (c *Core) existing(ctx context.Context, db, schema, table string) (id, rev int64, opts PolicyOptions, err error) {
	err = c.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id, revision, enabled, warm_indexes, warm_toast, newest_partitions, priority, target_percent, warm_standbys FROM kingres_cp.warm_policy
			WHERE database_name = $1 AND schema_name = $2 AND table_name = $3`, db, schema, table).Scan(&id, &rev, &opts.Enabled, &opts.Indexes, &opts.Toast, &opts.NewestPartitions, &opts.Priority, &opts.TargetPercent, &opts.Standbys)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, PolicyOptions{}, nil
	}
	return id, rev, opts, err
}

// mergeGiven is the options of a replace: the members that the body named come from the request, every other member keeps the stored value.
func mergeGiven(stored, req PolicyOptions, given map[string]bool) PolicyOptions {
	out := stored
	if given["enabled"] {
		out.Enabled = req.Enabled
	}
	if given["indexes"] {
		out.Indexes = req.Indexes
	}
	if given["toast"] {
		out.Toast = req.Toast
	}
	if given["newestPartitions"] {
		out.NewestPartitions = req.NewestPartitions
	}
	if given["priority"] {
		out.Priority = req.Priority
	}
	if given["targetPercent"] {
		out.TargetPercent = req.TargetPercent
	}
	if given["standbys"] {
		out.Standbys = req.Standbys
	}
	return out
}

func (c *Core) requireDatabaseOn(ctx context.Context, db string) error {
	d, err := c.Database(ctx, db)
	if err != nil {
		return err
	}
	if d == nil || !d.Enabled {
		return problem.New(problem.WarmupDatabaseOff, "Warm-up is not switched on for the database "+db+"; switch it on first.")
	}
	return nil
}

type candidate struct {
	opts     PolicyOptions
	servers  []ServerInspect
	anchor   wire.WarmPolicyState
	figures  []InstanceFigures
	newSize  map[Key]int64
	exact    map[Key]bool
	count    map[Key]int
	id, rev  int64
	others   map[Key]int64
	oldSize  map[Key]int64
	settings Settings
}

// prepare is what the three writes share: the options, the inspect of every server, the acceptance, the figures and the sizes.
func (c *Core) prepare(ctx context.Context, insp Inspector, db, schema, table string, req PolicyRequest) (*candidate, error) {
	s, err := c.Reader.Read(ctx)
	if err != nil {
		return nil, UnreadableProblem()
	}
	cd := &candidate{opts: defaultOptions(), settings: s}
	if req.Options != nil {
		cd.opts = *req.Options
	}
	given := cd.opts
	if errs := cd.opts.Validate(); len(errs) > 0 {
		return nil, problem.Validation("The policy is invalid.", errs...)
	}
	if err := c.requireDatabaseOn(ctx, db); err != nil {
		return nil, err
	}
	var stored PolicyOptions
	if cd.id, cd.rev, stored, err = c.existing(ctx, db, schema, table); err != nil {
		return nil, err
	}
	if cd.id != 0 && req.Given != nil {
		cd.opts = mergeGiven(stored, given, req.Given)
	}
	newest := 0
	if cd.opts.NewestPartitions != nil {
		newest = *cd.opts.NewestPartitions
	}
	servers, err := insp.Inspect(ctx, wire.WarmInspectRequest{Exact: true, MaxRelations: s.Limits.MaxRelationsPerPolicy, Databases: []wire.WarmDatabaseRef{{Name: db,
		Policies: []wire.WarmPolicyRef{{PolicyID: 0, Schema: schema, Table: table, Options: wire.WarmOptions{Indexes: cd.opts.Indexes, Toast: cd.opts.Toast, NewestPartitions: newest}}}}}})
	if err != nil {
		return nil, UnreadableProblem()
	}
	cd.servers = servers
	if cd.anchor, err = acceptance(servers); err != nil {
		return nil, err
	}
	if cd.figures, err = c.figures(ctx, servers, s); err != nil {
		return nil, err
	}
	cd.newSize, cd.exact, cd.count = map[Key]int64{}, map[Key]bool{}, map[Key]int{}
	for _, sv := range servers {
		for _, i := range sv.Instances {
			if p, ok := stateOf(i); ok && p.State == "ok" && cd.opts.Enabled {
				k := Key{sv.ServerID, i.InstanceID}
				cd.newSize[k], cd.exact[k], cd.count[k] = p.ExpectedBytes, p.ExpectedExact, p.Relations
			}
		}
	}
	cd.others, cd.oldSize, err = c.demands(ctx, cd.id)
	return cd, err
}

// budgetProblem is the 409 warm_budget_exceeded with the figures of every instance.
func budgetProblem(rows []BudgetRow) *problem.Problem {
	p := problem.New(problem.WarmBudgetExceeded, "The policy does not fit the warm budget of at least one instance; the figures are listed for every instance.")
	p.Instances = rows
	return p
}

// PutPolicy creates or replaces the policy of a table. A replace carries the revision it read (409 revision_conflict otherwise).
func (c *Core) PutPolicy(ctx context.Context, insp Inspector, actor, db, schema, table string, req PolicyRequest) (Policy, error) {
	if sys := systemSchema(schema); sys {
		return Policy{}, problem.New(problem.TableNotWarmable, "A table of a system schema is never warmed.")
	}
	cd, err := c.prepare(ctx, insp, db, schema, table, req)
	if err != nil {
		return Policy{}, err
	}
	if cd.id != 0 && req.Revision != nil && *req.Revision != cd.rev {
		return Policy{}, problem.New(problem.RevisionConflict, "The policy was changed after it was read; read it again.")
	}
	if cd.id == 0 && req.Revision != nil {
		return Policy{}, problem.New(problem.RevisionConflict, "The policy does not exist; a revision belongs to a replace.")
	}
	if rows, refused := Evaluate(cd.figures, cd.others, cd.oldSize, cd.newSize); refused {
		return Policy{}, budgetProblem(rows)
	}
	o := cd.opts
	readRev := cd.rev
	err = c.Run(ctx, func(tx pgx.Tx) error {
		if cd.id == 0 {
			return tx.QueryRow(ctx, `INSERT INTO kingres_cp.warm_policy (database_name, schema_name, table_name, enabled, warm_indexes, warm_toast, newest_partitions, priority, target_percent, warm_standbys,
					bound_database_oid, bound_table_oid, bound_relkind, bound_signature, bound_by, created_by, updated_by)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::pg_catalog.int8::pg_catalog.oid, $12::pg_catalog.int8::pg_catalog.oid, $13, $14, $15, $15, $15) RETURNING id`,
				db, schema, table, o.Enabled, o.Indexes, o.Toast, o.NewestPartitions, o.Priority, o.TargetPercent, o.Standbys,
				int64(cd.anchor.DatabaseOID), int64(cd.anchor.RootOID), relkindOf(cd.anchor), cd.anchor.RootSignature, actor).Scan(&cd.id)
		}
		// A replace writes only over the revision that it read (and merged its partial body with): a policy that changed in the meantime is a conflict, so
		// that two concurrent partial sets never lose an update (review of pull request #93).
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_policy SET enabled = $2, warm_indexes = $3, warm_toast = $4, newest_partitions = $5, priority = $6, target_percent = $7, warm_standbys = $8,
				revision = revision + 1, updated_at = now(), updated_by = $9 WHERE id = $1 AND revision = $10`,
			cd.id, o.Enabled, o.Indexes, o.Toast, o.NewestPartitions, o.Priority, o.TargetPercent, o.Standbys, actor, readRev)
		if err == nil && tag.RowsAffected() == 0 {
			return problem.New(problem.RevisionConflict, "The policy was changed after it was read; read it again.")
		}
		return err
	})
	if err != nil {
		return Policy{}, err
	}
	return c.Policy(ctx, db, schema, table)
}

func relkindOf(p wire.WarmPolicyState) string {
	if p.RootKind == "p" {
		return "p"
	}
	return "r"
}

func systemSchema(s string) bool {
	switch s {
	case "pg_catalog", "information_schema", "kingres", "kingres_cp":
		return true
	}
	return strings.HasPrefix(s, "pg_toast") || strings.HasPrefix(s, "pg_temp")
}

// PreviewPolicy is the same arithmetic without a write: the sizes per instance and the room that the budget leaves. A selection that does not fit is a
// 200 with fits false (the same figures as the refusal of a put).
func (c *Core) PreviewPolicy(ctx context.Context, insp Inspector, db, schema, table string, req PolicyRequest) (Preview, error) {
	cd, err := c.prepare(ctx, insp, db, schema, table, req)
	if err != nil {
		return Preview{}, err
	}
	_, refused := Evaluate(cd.figures, cd.others, cd.oldSize, cd.newSize)
	out := Preview{Fits: !refused, Instances: []PreviewInstance{}}
	for _, f := range cd.figures {
		k := Key{f.ServerID, f.InstanceID}
		budget := f.BudgetBytes()
		out.Instances = append(out.Instances, PreviewInstance{ServerID: f.ServerID, InstanceID: f.InstanceID, Relations: cd.count[k], Bytes: cd.newSize[k], Exact: cd.exact[k],
			BudgetBytes: budget, UsedBytes: cd.others[k], LeftBytes: budget - cd.others[k] - cd.newSize[k]})
	}
	return out, nil
}

// AdoptPolicy binds a policy in the state tableChanged to the table now at its name: only if it is still the table the page showed (409 adopt_stale
// otherwise) and only if that table passes the acceptance of a new policy with the options of the policy.
func (c *Core) AdoptPolicy(ctx context.Context, insp Inspector, actor, db, schema, table string, req AdoptRequest) (Policy, error) {
	cur, err := c.Policy(ctx, db, schema, table)
	if err != nil {
		return Policy{}, err
	}
	switch cur.Binding.State {
	case "ok":
		return Policy{}, problem.New(problem.PolicyBindingOK, "The policy still belongs to the table at its name; there is nothing to adopt.")
	case "tableMissing":
		return Policy{}, problem.New(problem.TableNotFound, "There is no table at that name now; there is nothing to adopt.")
	}
	opts := cur.Options
	cd, err := c.prepare(ctx, insp, db, schema, table, PolicyRequest{Options: &opts})
	if err != nil {
		var pe *problem.Problem
		if errors.As(err, &pe) && pe.Code == problem.NotFound {
			return Policy{}, problem.New(problem.TableNotFound, "There is no table at that name now; there is nothing to adopt.")
		}
		return Policy{}, err
	}
	if int64(cd.anchor.RootOID) != req.ExpectedTableOID || int64(cd.anchor.DatabaseOID) != req.ExpectedDatabaseOID {
		return Policy{}, problem.New(problem.AdoptStale, "The table at the name is not the one that was shown; look at it again.")
	}
	// The same budget arithmetic as a new policy: the table now at the name may be larger than the one the policy was made for.
	if rows, refused := Evaluate(cd.figures, cd.others, cd.oldSize, cd.newSize); refused {
		return Policy{}, budgetProblem(rows)
	}
	err = c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.warm_policy SET bound_database_oid = $2::pg_catalog.int8::pg_catalog.oid, bound_table_oid = $3::pg_catalog.int8::pg_catalog.oid, bound_signature = $4,
				bound_at = now(), bound_by = $5, binding = 'ok', binding_checked_at = now(), revision = revision + 1, updated_at = now(), updated_by = $5 WHERE id = $1`,
			cur.ID, int64(cd.anchor.DatabaseOID), int64(cd.anchor.RootOID), cd.anchor.RootSignature, actor)
		return err
	})
	if err != nil {
		return Policy{}, err
	}
	return c.Policy(ctx, db, schema, table)
}

// ParsePolicyRequest reads the body of putWarmPolicy and previewWarmPolicy: the options that are absent keep the stored value of an existing policy and the defaults of
// a new one (Given names the members that the body carried; a member of the body that is not an option or the revision is refused).
func ParsePolicyRequest(raw []byte) (PolicyRequest, error) {
	var in struct {
		Options  json.RawMessage `json:"options"`
		Revision *int64          `json:"revision"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return PolicyRequest{}, problem.Validation("The request is invalid.", problem.FieldError{Field: "/", Message: "is not a valid policy request", Code: "type"})
	}
	req := PolicyRequest{Revision: in.Revision}
	req.Given = map[string]bool{}
	if len(in.Options) > 0 && string(in.Options) != "null" {
		o := defaultOptions()
		d := json.NewDecoder(bytes.NewReader(in.Options))
		d.DisallowUnknownFields()
		if err := d.Decode(&o); err != nil {
			return PolicyRequest{}, problem.Validation("The options are invalid.", problem.FieldError{Field: "/options", Message: "is not a valid set of options", Code: "type"})
		}
		var members map[string]json.RawMessage
		_ = json.Unmarshal(in.Options, &members)
		for k := range members {
			req.Given[k] = true
		}
		req.Options = &o
	}
	return req, nil
}
