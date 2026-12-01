// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// Core is everything of the feature that lives in the system database: the settings, and the rows of the migration "warm". It holds no
// switch of its own (Reader reads the document at every call).
type Core struct {
	Run     RunTx
	Reader  *Reader
	Service *Service
}

// New builds the core over a function that runs a transaction on the system database of the control plane.
func New(run RunTx) *Core {
	r := &Reader{Store: PGStore{Run: run}}
	return &Core{Run: run, Reader: r, Service: &Service{Reader: r}}
}

// ServerSettings are the overrides of one server (schema ServerWarmupSettings).
type ServerSettings struct {
	ServerID                    string    `json:"serverId"`
	BudgetPercent               *int      `json:"budgetPercent"`
	ReadLimitMegabytesPerSecond *int      `json:"readLimitMegabytesPerSecond"`
	MemoryCeilingPercent        *int      `json:"memoryCeilingPercent"`
	UpdatedAt                   time.Time `json:"updatedAt"`
	UpdatedBy                   string    `json:"updatedBy"`
}

// ServerSettingsRequest is the body of setServerWarmupSettings: a member that is absent or null removes its override.
type ServerSettingsRequest struct {
	BudgetPercent               *int `json:"budgetPercent"`
	ReadLimitMegabytesPerSecond *int `json:"readLimitMegabytesPerSecond"`
	MemoryCeilingPercent        *int `json:"memoryCeilingPercent"`
}

// SettingsView is the answer of getWarmupSettings (schema WarmupSettings).
type SettingsView struct {
	Settings
	Servers  []ServerSettings `json:"servers"`
	Warnings []Warning        `json:"warnings"`
}

// View reads the settings with the overrides of the servers. Warnings are the members of the stored document outside their tested range.
func (c *Core) View(ctx context.Context) (SettingsView, error) {
	s, err := c.Reader.Read(ctx)
	if err != nil {
		return SettingsView{}, UnreadableProblem()
	}
	servers, err := c.ServerSettings(ctx)
	if err != nil {
		return SettingsView{}, err
	}
	_, _, warnings := s.Validate()
	if warnings == nil {
		warnings = []Warning{}
	}
	return SettingsView{Settings: s, Servers: servers, Warnings: warnings}, nil
}

// ServerSettings lists the servers that have an override.
func (c *Core) ServerSettings(ctx context.Context) ([]ServerSettings, error) {
	out := []ServerSettings{}
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT server_id, budget_percent, read_limit_mb_s, ceiling_percent, updated_at, updated_by FROM kingres_cp.warm_server_setting ORDER BY server_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s ServerSettings
			if err := rows.Scan(&s.ServerID, &s.BudgetPercent, &s.ReadLimitMegabytesPerSecond, &s.MemoryCeilingPercent, &s.UpdatedAt, &s.UpdatedBy); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

// SetServerSettings replaces the overrides of a server. When all three are null the row is removed. The server must be known to the cluster:
// known tells it (the control plane's server list), and an unknown one is 404.
func (c *Core) SetServerSettings(ctx context.Context, serverID, actor string, req ServerSettingsRequest, known func(context.Context, string) (bool, error)) (ServerSettings, error) {
	var errs []problem.FieldError
	check := func(name string, v *int, lo, hi int) {
		if v != nil && (*v < lo || *v > hi) {
			errs = append(errs, problem.FieldError{Field: "/" + name, Message: "out of range", Code: "out_of_range"})
		}
	}
	check("budgetPercent", req.BudgetPercent, 5, 90)
	check("readLimitMegabytesPerSecond", req.ReadLimitMegabytesPerSecond, 1, 1024)
	check("memoryCeilingPercent", req.MemoryCeilingPercent, 10, 60)
	if len(errs) > 0 {
		return ServerSettings{}, problem.Validation("The overrides are invalid.", errs...)
	}
	if known != nil {
		ok, err := known(ctx, serverID)
		if err != nil {
			return ServerSettings{}, UnreadableProblem()
		}
		if !ok {
			return ServerSettings{}, problem.New(problem.NotFound, "No such server.")
		}
	}
	out := ServerSettings{ServerID: serverID, UpdatedBy: actor, UpdatedAt: time.Now().UTC()}
	err := c.Run(ctx, func(tx pgx.Tx) error {
		if req.BudgetPercent == nil && req.ReadLimitMegabytesPerSecond == nil && req.MemoryCeilingPercent == nil {
			_, err := tx.Exec(ctx, `DELETE FROM kingres_cp.warm_server_setting WHERE server_id = $1`, serverID)
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO kingres_cp.warm_server_setting (server_id, budget_percent, read_limit_mb_s, ceiling_percent, updated_by)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (server_id) DO UPDATE SET budget_percent = EXCLUDED.budget_percent, read_limit_mb_s = EXCLUDED.read_limit_mb_s,
				ceiling_percent = EXCLUDED.ceiling_percent, updated_at = now(), updated_by = EXCLUDED.updated_by
			RETURNING budget_percent, read_limit_mb_s, ceiling_percent, updated_at`,
			serverID, req.BudgetPercent, req.ReadLimitMegabytesPerSecond, req.MemoryCeilingPercent, actor).
			Scan(&out.BudgetPercent, &out.ReadLimitMegabytesPerSecond, &out.MemoryCeilingPercent, &out.UpdatedAt)
	})
	return out, err
}

// Overview is the answer of getWarmup (schema WarmupOverview).
type Overview struct {
	Enabled     bool        `json:"enabled"`
	Generation  int64       `json:"generation"`
	Parts       PartsView   `json:"parts"`
	PausedUntil *time.Time  `json:"pausedUntil"`
	Unfinished  Unfinished  `json:"unfinished"`
	PausedRuns  []PausedRun `json:"pausedRuns"`
}

// PartsView says whether each part works now (the master switch and the switch of the part).
type PartsView struct {
	Manual      bool `json:"manual"`
	AutoPrewarm bool `json:"autoPrewarm"`
	Keeper      bool `json:"keeper"`
	Advice      bool `json:"advice"`
	Profiles    bool `json:"profiles"`
	WalMove     bool `json:"walMove"`
}

// Unfinished is what was started before and is not finished: it is shown while the feature is off.
type Unfinished struct {
	WalMoves      []UnfinishedMove  `json:"walMoves"`
	MemoryApplies []UnfinishedApply `json:"memoryApplies"`
	StagedMemory  []StagedInstance  `json:"stagedMemory"`
}

// UnfinishedMove is a wal.move task that is not finished.
type UnfinishedMove struct {
	TaskID   int64  `json:"taskId"`
	ServerID string `json:"serverId"`
	State    string `json:"state"`
}

// UnfinishedApply is a memory.apply task that is not finished.
type UnfinishedApply struct {
	TaskID int64  `json:"taskId"`
	State  string `json:"state"`
}

// StagedInstance is an instance that holds a staged memory change that no restart took up.
type StagedInstance struct {
	ServerID   string `json:"serverId"`
	InstanceID int    `json:"instanceId"`
}

// PausedRun is a paused run with the time it was paused.
type PausedRun struct {
	RunID    int64     `json:"runId"`
	PausedAt time.Time `json:"pausedAt"`
}

// Overview reads the switches and the unfinished operations of the phase from the system database. It opens no session on any instance
// and works while the feature is off.
func (c *Core) Overview(ctx context.Context) (Overview, error) {
	s, err := c.Reader.Read(ctx)
	if err != nil {
		return Overview{}, UnreadableProblem()
	}
	o := Overview{
		Enabled: s.Enabled, Generation: s.Generation, PausedUntil: s.PausedUntil,
		Parts: PartsView{
			Manual: s.PartEnabled(PartManual), AutoPrewarm: s.PartEnabled(PartAutoPrewarm), Keeper: s.PartEnabled(PartKeeper),
			Advice: s.PartEnabled(PartAdvice), Profiles: s.PartEnabled(PartProfiles), WalMove: s.PartEnabled(PartWalMove),
		},
		Unfinished: Unfinished{WalMoves: []UnfinishedMove{}, MemoryApplies: []UnfinishedApply{}, StagedMemory: []StagedInstance{}},
		PausedRuns: []PausedRun{},
	}
	err = c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, kind, subject_id, state FROM kingres_cp.task WHERE kind IN ('wal.move', 'memory.apply') AND state IN ('pending', 'running', 'paused') ORDER BY id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var kind, subject, state string
			if err := rows.Scan(&id, &kind, &subject, &state); err != nil {
				rows.Close()
				return err
			}
			if kind == "wal.move" {
				o.Unfinished.WalMoves = append(o.Unfinished.WalMoves, UnfinishedMove{TaskID: id, ServerID: subject, State: state})
			} else {
				o.Unfinished.MemoryApplies = append(o.Unfinished.MemoryApplies, UnfinishedApply{TaskID: id, State: state})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		pr, err := tx.Query(ctx, `SELECT id, paused_at FROM kingres_cp.warm_run WHERE paused AND state IN ('pending', 'running', 'paused') AND paused_at IS NOT NULL ORDER BY id`)
		if err != nil {
			return err
		}
		defer pr.Close()
		for pr.Next() {
			var p PausedRun
			if err := pr.Scan(&p.RunID, &p.PausedAt); err != nil {
				return err
			}
			o.PausedRuns = append(o.PausedRuns, p)
		}
		return pr.Err()
	})
	return o, err
}

// DatabaseEntry is one database with its switch (schema WarmupDatabase).
type DatabaseEntry struct {
	Database  string          `json:"database"`
	Enabled   bool            `json:"enabled"`
	State     string          `json:"state"`
	Reason    *string         `json:"reason"`
	Installed json.RawMessage `json:"installed"`
	ChangedAt time.Time       `json:"changedAt"`
	ChangedBy string          `json:"changedBy"`
	TaskID    *int64          `json:"taskId"`
}

// DatabasePage is a page of databases.
type DatabasePage struct {
	Items      []DatabaseEntry `json:"items"`
	NextCursor *string         `json:"nextCursor"`
}

// Databases lists the databases that have a row (an administrator switched Warm-up on, or off again), by name.
func (c *Core) Databases(ctx context.Context, pg store.Page) (DatabasePage, error) {
	after, err := store.DecodeTextKey(pg.Cursor, 1)
	if err != nil {
		return DatabasePage{}, problem.Validation("The cursor is invalid.", problem.FieldError{Field: "cursor", Message: "is not a cursor of this list", Code: "invalid"})
	}
	last := ""
	if after != nil {
		last = after[0]
	}
	out := DatabasePage{Items: []DatabaseEntry{}}
	err = c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT database_name, enabled, state, reason, installed, changed_at, changed_by, install_task_id
			FROM kingres_cp.warm_database WHERE database_name > $1 ORDER BY database_name LIMIT $2`, last, pg.Limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d DatabaseEntry
			if err := rows.Scan(&d.Database, &d.Enabled, &d.State, &d.Reason, &d.Installed, &d.ChangedAt, &d.ChangedBy, &d.TaskID); err != nil {
				return err
			}
			out.Items = append(out.Items, d)
		}
		return rows.Err()
	})
	if err != nil {
		return DatabasePage{}, err
	}
	if len(out.Items) > pg.Limit {
		out.Items = out.Items[:pg.Limit]
		n := store.EncodeTextKey(out.Items[len(out.Items)-1].Database)
		out.NextCursor = &n
	}
	return out, nil
}

// PolicyOptions are the options of a warm policy (schema WarmPolicyOptions).
type PolicyOptions struct {
	Enabled          bool  `json:"enabled"`
	Indexes          bool  `json:"indexes"`
	Toast            bool  `json:"toast"`
	NewestPartitions *int  `json:"newestPartitions"`
	Priority         int   `json:"priority"`
	TargetPercent    int   `json:"targetPercent"`
	Standbys         *bool `json:"standbys"`
}

// Binding says whether the policy still means the table it was made for.
type Binding struct {
	State          string     `json:"state"`
	BoundOid       int64      `json:"boundOid"`
	BoundSignature string     `json:"boundSignature"`
	NowOid         *int64     `json:"nowOid"`
	NowSignature   *string    `json:"nowSignature"`
	SameColumns    *bool      `json:"sameColumns"`
	CheckedAt      *time.Time `json:"checkedAt"`
}

// InstanceState is what the keeper last saw of a policy on one instance (schema WarmInstanceState).
type InstanceState struct {
	ServerID          string     `json:"serverId"`
	InstanceID        int        `json:"instanceId"`
	Role              string     `json:"role"`
	State             string     `json:"state"`
	Reason            *string    `json:"reason"`
	Relations         int        `json:"relations"`
	ExpectedBytes     int64      `json:"expectedBytes"`
	ExpectedExact     bool       `json:"expectedExact"`
	ResidentBytes     *int64     `json:"residentBytes"`
	ObservedAt        *time.Time `json:"observedAt"`
	Stale             bool       `json:"stale"`
	TargetPercent     int        `json:"targetPercent"`
	LastPassAt        *time.Time `json:"lastPassAt"`
	LastPassReason    *string    `json:"lastPassReason"`
	NextPassNotBefore *time.Time `json:"nextPassNotBefore"`
}

// Policy is a warm table (schema WarmPolicy).
type Policy struct {
	ID        int64           `json:"id"`
	Database  string          `json:"database"`
	Schema    string          `json:"schema"`
	Table     string          `json:"table"`
	Options   PolicyOptions   `json:"options"`
	Binding   Binding         `json:"binding"`
	State     string          `json:"state"`
	Instances []InstanceState `json:"instances"`
	Revision  int64           `json:"revision"`
	CreatedAt time.Time       `json:"createdAt"`
	CreatedBy string          `json:"createdBy"`
	UpdatedAt time.Time       `json:"updatedAt"`
	UpdatedBy string          `json:"updatedBy"`
}

// PolicyPage is a page of policies.
type PolicyPage struct {
	Items      []Policy `json:"items"`
	NextCursor *string  `json:"nextCursor"`
}

// severity orders the instance states: the worst first. The state of a policy is the worst over its instances.
var severity = []string{"failed", "tableChanged", "tableMissing", "belowTarget", "overBudget", "waiting", "warming", "absent", "unknown", "off", "warm"}

func worst(states []InstanceState, opts PolicyOptions, binding string) string {
	if !opts.Enabled {
		return "off"
	}
	if binding != "ok" {
		return binding
	}
	if len(states) == 0 {
		return "unknown"
	}
	best := len(severity)
	for _, s := range states {
		for i, v := range severity {
			if v == s.State && i < best {
				best = i
			}
		}
	}
	if best == len(severity) {
		return "unknown"
	}
	return severity[best]
}

// PolicyFilter selects policies.
type PolicyFilter struct {
	Database string
	State    string
	Binding  string
}

const policyColumns = `p.id, p.database_name, p.schema_name, p.table_name, p.enabled, p.warm_indexes, p.warm_toast, p.newest_partitions, p.priority,
	p.target_percent, p.warm_standbys, p.bound_table_oid::bigint, p.bound_signature, p.binding, p.binding_checked_at, p.revision,
	p.created_at, p.created_by, p.updated_at, p.updated_by`

func scanPolicy(row pgx.Row) (Policy, error) {
	var p Policy
	err := row.Scan(&p.ID, &p.Database, &p.Schema, &p.Table, &p.Options.Enabled, &p.Options.Indexes, &p.Options.Toast, &p.Options.NewestPartitions,
		&p.Options.Priority, &p.Options.TargetPercent, &p.Options.Standbys, &p.Binding.BoundOid, &p.Binding.BoundSignature, &p.Binding.State,
		&p.Binding.CheckedAt, &p.Revision, &p.CreatedAt, &p.CreatedBy, &p.UpdatedAt, &p.UpdatedBy)
	p.Instances = []InstanceState{}
	return p, err
}

// attachStates reads the rows of warm_observed of the policies and sets the state of each policy.
func attachStates(ctx context.Context, tx pgx.Tx, ps []Policy, defaultStandbys bool, now time.Time, keeperInterval time.Duration) error {
	if len(ps) == 0 {
		return nil
	}
	ids := make([]int64, len(ps))
	at := map[int64]int{}
	for i, p := range ps {
		ids[i] = p.ID
		at[p.ID] = i
	}
	rows, err := tx.Query(ctx, `SELECT policy_id, server_id, instance_id, role, state, reason, relations, expected_bytes, expected_exact, resident_bytes, observed_at,
			last_pass_at, last_pass_reason, next_pass_not_before
		FROM kingres_cp.warm_observed WHERE policy_id = ANY($1) ORDER BY policy_id, server_id, instance_id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var s InstanceState
		if err := rows.Scan(&id, &s.ServerID, &s.InstanceID, &s.Role, &s.State, &s.Reason, &s.Relations, &s.ExpectedBytes, &s.ExpectedExact, &s.ResidentBytes,
			&s.ObservedAt, &s.LastPassAt, &s.LastPassReason, &s.NextPassNotBefore); err != nil {
			return err
		}
		i := at[id]
		s.TargetPercent = ps[i].Options.TargetPercent
		// A reading older than the interval of the keeper is shown as stale (the keeper is dormant, paused or giving way).
		s.Stale = s.ObservedAt != nil && now.Sub(*s.ObservedAt) > keeperInterval
		ps[i].Instances = append(ps[i].Instances, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range ps {
		ps[i].State = worst(ps[i].Instances, ps[i].Options, ps[i].Binding.State)
	}
	return nil
}

// Policies lists the policies by id with their state per instance. The state filter is applied to the state of the policy.
func (c *Core) Policies(ctx context.Context, f PolicyFilter, pg store.Page) (PolicyPage, error) {
	key, _, err := store.DecodeKey(pg.Cursor)
	if err != nil {
		return PolicyPage{}, problem.Validation("The cursor is invalid.", problem.FieldError{Field: "cursor", Message: "is not a cursor of this list", Code: "invalid"})
	}
	s, err := c.Reader.Read(ctx)
	if err != nil {
		return PolicyPage{}, UnreadableProblem()
	}
	interval := time.Duration(s.Keeper.IntervalSeconds) * time.Second
	out := PolicyPage{Items: []Policy{}}
	err = c.Run(ctx, func(tx pgx.Tx) error {
		// The state is derived, so a state filter reads on until the page is full.
		last := key
		for len(out.Items) <= pg.Limit {
			rows, err := tx.Query(ctx, `SELECT `+policyColumns+` FROM kingres_cp.warm_policy p
				WHERE p.id > $1 AND ($2 = '' OR p.database_name = $2) AND ($3 = '' OR p.binding = $3) ORDER BY p.id LIMIT 200`, last, f.Database, f.Binding)
			if err != nil {
				return err
			}
			var batch []Policy
			for rows.Next() {
				p, err := scanPolicy(rows)
				if err != nil {
					rows.Close()
					return err
				}
				batch = append(batch, p)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if len(batch) == 0 {
				return nil
			}
			if err := attachStates(ctx, tx, batch, s.Keeper.WarmStandbys, time.Now(), interval); err != nil {
				return err
			}
			for _, p := range batch {
				last = p.ID
				if f.State == "" || p.State == f.State {
					out.Items = append(out.Items, p)
					if len(out.Items) > pg.Limit {
						return nil
					}
				}
			}
			if len(batch) < 200 {
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return PolicyPage{}, err
	}
	if len(out.Items) > pg.Limit {
		out.Items = out.Items[:pg.Limit]
		n := store.EncodeKey(out.Items[len(out.Items)-1].ID)
		out.NextCursor = &n
	}
	return out, nil
}

// Policy reads the policy of a table; a problem 404 when the table has none.
func (c *Core) Policy(ctx context.Context, database, schema, table string) (Policy, error) {
	s, err := c.Reader.Read(ctx)
	if err != nil {
		return Policy{}, UnreadableProblem()
	}
	var out Policy
	err = c.Run(ctx, func(tx pgx.Tx) error {
		p, err := scanPolicy(tx.QueryRow(ctx, `SELECT `+policyColumns+` FROM kingres_cp.warm_policy p WHERE p.database_name = $1 AND p.schema_name = $2 AND p.table_name = $3`, database, schema, table))
		if err != nil {
			return err
		}
		ps := []Policy{p}
		if err := attachStates(ctx, tx, ps, s.Keeper.WarmStandbys, time.Now(), time.Duration(s.Keeper.IntervalSeconds)*time.Second); err != nil {
			return err
		}
		out = ps[0]
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Policy{}, problem.New(problem.NotFound, "The table has no warm policy.")
	}
	return out, err
}

// DeletePolicy removes the policy of a table (nothing is evicted); 404 when there is none.
func (c *Core) DeletePolicy(ctx context.Context, database, schema, table string) error {
	var n int64
	err := c.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM kingres_cp.warm_policy WHERE database_name = $1 AND schema_name = $2 AND table_name = $3`, database, schema, table)
		n = tag.RowsAffected()
		return err
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return problem.New(problem.NotFound, "The table has no warm policy.")
	}
	return nil
}

// Database reads the row of one database: nil when it has none.
func (c *Core) Database(ctx context.Context, name string) (*DatabaseEntry, error) {
	var d DatabaseEntry
	err := c.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT database_name, enabled, state, reason, installed, changed_at, changed_by, install_task_id FROM kingres_cp.warm_database WHERE database_name = $1`, name).
			Scan(&d.Database, &d.Enabled, &d.State, &d.Reason, &d.Installed, &d.ChangedAt, &d.ChangedBy, &d.TaskID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}
