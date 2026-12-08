// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Adoption of an existing database into the control plane (GitHub issue 59, release 0.4.0, ADR 0070, docs/design/adopt-database-issue59.md).
//
// Adoption writes the registry row of a database that exists (kingres_cp.database_setting, and kingres_cp.database_adoption as the evidence) and nothing else
// that matters. It moves, copies, rewrites and drops no data, and it CREATES NO DATABASE ON ANY SERVER: a database that SQL made exists where the statement ran;
// where it is missing it stays missing (the check missing_on). Only on request does it install kingres_ledger, change the owner or set the durability. It never
// enables sharding and never installs the analytics extensions. There is no way back in 0.4.0 (owner decision Q59-2).

// KindDatabaseAdopt is the task kind of an adoption.
const KindDatabaseAdopt = task.KindDatabaseAdopt

// Kinds of ApplyLocal for the steps of an adoption on the other servers.
const (
	ApplyAdoptOwner      = "database.adopt.owner"
	ApplyAdoptLedger     = "database.adopt.ledger"
	ApplyAdoptDurability = "database.adopt.durability"
)

// adoptApply is the parameter of the three kinds above.
type adoptApply struct {
	Name       string `json:"name"`
	Owner      string `json:"owner,omitempty"`
	Durability string `json:"durability,omitempty"`
}

// adoptParams is the input of the task.
type adoptParams struct {
	Name string `json:"name"`
	// Request is the request as it was accepted; the first step reads the facts again and runs the checks again on it.
	Request api.AdoptDatabaseRequest `json:"request"`
	Actor   string                   `json:"actor"`
	// OwnerBefore is the owner when the request was made; Owner the new one ("" keeps it).
	OwnerBefore string `json:"ownerBefore"`
	Owner       string `json:"owner,omitempty"`
	// LedgerMode is the mode that is recorded (off or optIn); InstallLedger tells whether the extension is installed by the task (never for a ledger that is
	// there already).
	LedgerMode    string `json:"ledgerMode"`
	InstallLedger bool   `json:"installLedger,omitempty"`
	DigestSeconds int    `json:"digestIntervalSeconds"`
	// Durability is the level that the request names (applied); Recorded is the level that is stored.
	Durability string `json:"durability,omitempty"`
	Recorded   string `json:"recorded"`
	// Fingerprints are the fingerprints of the instance that each server answered with when the request was made (this server under its own name); every step
	// compares them again and fails the task when a failover or another move of a primary changed one.
	Fingerprints map[string]string `json:"fingerprints,omitempty"`
	// Servers are the OTHER servers where the database exists when the task was made: the steps visit them and no server else.
	Servers     []string                      `json:"servers,omitempty"`
	Preflight   api.DatabaseAdoptionPreflight `json:"preflight"`
	Acknowledge []string                      `json:"acknowledge,omitempty"`
}

// ------------------------------------------------------------------ facts

// gatherAdoption reads the database on every server: this one first, then each other, which answers the internal call POST /database/inspect.
func (o *Ops) gatherAdoption(ctx context.Context, name string, extraRoles ...string) (adoptFacts, error) {
	f := adoptFacts{Name: name, Self: o.ServerHost, Insp: map[string]DatabaseInspection{}, Registry: o.registry()}
	self, err := o.InspectDatabaseLocal(ctx, DatabaseInspectRequest{Database: name, Roles: adoptNonEmpty(extraRoles), WithOwner: true})
	if err != nil {
		return f, err
	}
	f.Order = []string{f.Self}
	f.Insp[f.Self] = self
	others := o.others(ctx)
	if len(others) > 0 {
		ins, ok := o.Fanout.(DatabaseInspector)
		if !ok {
			return f, problem.New(problem.ServiceUnavailable, "This server cannot read the other servers for the preflight.").WithRetryAfter(5)
		}
		roles := adoptNonEmpty(append([]string{self.Owner}, extraRoles...))
		for _, s := range others {
			f.Order = append(f.Order, s.ID)
			in, err := ins.InspectDatabase(ctx, s.ID, DatabaseInspectRequest{Database: name, Roles: roles})
			if err != nil {
				f.Unreachable = append(f.Unreachable, s.ID)
				continue
			}
			f.Insp[s.ID] = in
		}
	}
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.database_setting WHERE database_name = $1)`, name).Scan(&f.Managed); err != nil {
			return err
		}
		// A task that the adoption gives way to, or another task of the same database (kingres_cp.task_adopt_database, migration 0051).
		err := tx.QueryRow(ctx, `SELECT kind FROM kingres_cp.task
			 WHERE ((kind IN ('server.failover', 'replication.restorePreferredPrimaries', 'server.add', 'server.remove', 'server.leave', 'cluster.upgrade', 'cluster.upgrade.image', 'wal.move',
			                  'backup.restore.cluster', 'backup.restore.instance') AND state IN ('pending', 'running', 'paused'))
			        OR (kind = 'rebalance' AND state IN ('pending', 'running'))
			        OR (state IN ('pending', 'running', 'paused') AND $1 IN (kingres_cp.task_adopt_database(kind, subject_type, subject_id, input), kingres_cp.task_adopt_database_new(kind, input))))
			 LIMIT 1`, name).Scan(&f.Busy)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT coalesce(target, '') FROM kingres_cp.cluster_upgrade_state WHERE state = 'mixed'`).Scan(&f.MixedTarget)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	return f, wrap(err)
}

func adoptNonEmpty(s []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, x := range s {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// refusedProblem is the 409 that carries the checks.
func refusedProblem(p api.DatabaseAdoptionPreflight) *problem.Problem {
	rs := refusals(p)
	codes := make([]string, len(rs))
	for i, c := range rs {
		codes[i] = c.Code
	}
	return problem.New(problem.AdoptionRefused, "The database cannot be adopted: "+strings.Join(codes, ", ")+".").WithChecks(rs)
}

// GetDatabaseAdoption is the read-only preflight (getDatabaseAdoption). It changes nothing and is not audited.
func (o *Ops) GetDatabaseAdoption(ctx context.Context, name string) (api.DatabaseAdoptionPreflight, error) {
	f, err := o.gatherAdoption(ctx, name)
	if err != nil {
		return api.DatabaseAdoptionPreflight{}, err
	}
	if !anyExists(f) {
		return api.DatabaseAdoptionPreflight{}, problem.New(problem.NotFound, fmt.Sprintf("Database %q does not exist.", name))
	}
	p := evaluateAdoption(f, nil)
	if f.Managed {
		return p, refusedProblem(p)
	}
	return p, nil
}

func anyExists(f adoptFacts) bool {
	for _, in := range f.Insp {
		if in.Exists {
			return true
		}
	}
	return false
}

// ListUnmanagedDatabases lists the databases of this server that have no row, with whether each can be adopted (the full preflight is run for each).
func (o *Ops) ListUnmanagedDatabases(ctx context.Context) (api.UnmanagedDatabaseList, error) {
	if v, ok := o.adoptList.get(); ok {
		return v, nil
	}
	v, err := o.listUnmanagedDatabases(ctx)
	if err == nil {
		o.adoptList.set(v)
	}
	return v, err
}

// adoptListCache keeps the answer of ListUnmanagedDatabases for adoptListTTL; an adoption that ends drops it.
type adoptListCache struct {
	mu  sync.Mutex
	at  time.Time
	val api.UnmanagedDatabaseList
}

const (
	adoptListTTL = 30 * time.Second
	// adoptListChecked is how many databases of the list are checked on every server in one answer; the rest are listed unchecked (adoptable false, no
	// refusal counted) and are checked one by one with getDatabaseAdoption. adoptListBudget bounds the time of the checks.
	adoptListChecked = 25
	adoptListBudget  = 25 * time.Second
)

func (c *adoptListCache) get() (api.UnmanagedDatabaseList, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || time.Since(c.at) > adoptListTTL {
		return api.UnmanagedDatabaseList{}, false
	}
	return c.val, true
}

func (c *adoptListCache) set(v api.UnmanagedDatabaseList) {
	c.mu.Lock()
	c.at, c.val = time.Now(), v
	c.mu.Unlock()
}

func (c *adoptListCache) drop() {
	c.mu.Lock()
	c.at = time.Time{}
	c.mu.Unlock()
}

func (o *Ops) listUnmanagedDatabases(ctx context.Context) (api.UnmanagedDatabaseList, error) {
	out := api.UnmanagedDatabaseList{Items: []api.UnmanagedDatabase{}}
	budget, stop := context.WithTimeout(ctx, adoptListBudget)
	defer stop()
	var names []string
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT datname::pg_catalog.text FROM pg_catalog.pg_database d
			 WHERE NOT d.datistemplate AND d.datallowconn AND d.datname <> 'kingres_system' AND d.datname <> 'postgres'
			   AND NOT EXISTS (SELECT 1 FROM kingres_cp.database_setting s WHERE s.database_name = d.datname)
			 ORDER BY 1`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			names = append(names, n)
		}
		return rows.Err()
	})
	if err != nil {
		return out, wrap(err)
	}
	for i, n := range names {
		u := api.UnmanagedDatabase{Name: n}
		if i >= adoptListChecked || budget.Err() != nil {
			// not checked in this answer: listed with what pg_database says, not adoptable until it is checked
			if in, err := o.InspectDatabaseLocalShallow(ctx, n); err == nil && in.Exists && !in.Private {
				u.Owner, u.Encoding, u.SizeBytes = in.Owner, in.Encoding, in.SizeBytes
				out.Items = append(out.Items, u)
			}
			continue
		}
		f, err := o.gatherAdoption(budget, n)
		if err != nil {
			// a database that cannot be read is listed, not adoptable
			u.RefusalCount = 1
			out.Items = append(out.Items, u)
			continue
		}
		self := f.Insp[f.Self]
		if self.Private { // the private database of a task is not one that anybody adopts
			continue
		}
		p := evaluateAdoption(f, nil)
		u.Owner, u.Encoding, u.SizeBytes = self.Owner, self.Encoding, self.SizeBytes
		u.Adoptable, u.RefusalCount = p.Adoptable, len(refusals(p))
		out.Items = append(out.Items, u)
	}
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].Name < out.Items[j].Name })
	return out, nil
}

// ------------------------------------------------------------------ the request

// PrepareAdoptDatabase validates an adoption request, runs the preflight and returns the task input. Nothing changes. The second result is the details of the audit
// event (the audit event is also written when the request is refused, by the HTTP layer).
func (o *Ops) PrepareAdoptDatabase(ctx context.Context, actor, name string, req api.AdoptDatabaseRequest) (any, map[string]any, error) {
	var errs []problem.FieldError
	if req.Confirm != name {
		errs = append(errs, field("/confirm", "must be the name of the database, typed again", "confirm_mismatch"))
	}
	newOwner := ""
	if g := req.General; g != nil && g.Owner != "" {
		if _, err := sqlx.NewIdent(g.Owner); err != nil {
			errs = append(errs, field("/general/owner", "is not a valid role name", "pattern"))
		}
		newOwner = g.Owner
	}
	mode, digest := "", 3600
	if l := req.Ledger; l != nil {
		switch l.Mode {
		case "", "off", "optIn":
			mode = l.Mode
		case "appendOnly", "updatable":
			return nil, nil, problem.New(problem.UnsupportedOp, "A database-wide ledger mode of "+l.Mode+" is not supported yet; use optIn and enable the ledger per table.")
		default:
			errs = append(errs, field("/ledger/mode", "is not a ledger mode", "enum"))
		}
		if l.DigestIntervalSeconds != 0 {
			if l.DigestIntervalSeconds < 60 || l.DigestIntervalSeconds > 86400 {
				errs = append(errs, field("/ledger/digestIntervalSeconds", "must be between 60 and 86400", "out_of_range"))
			}
			digest = l.DigestIntervalSeconds
		}
	}
	if r := req.Replication; r != nil && r.Durability != "" {
		if _, ok := durabilityGUC[r.Durability]; !ok {
			errs = append(errs, field("/replication/durability", "must be async, sync or syncApply", "enum"))
		}
	}
	if len(errs) > 0 {
		return nil, nil, problem.Validation("The adoption request is invalid.", errs...)
	}
	f, err := o.gatherAdoption(ctx, name, newOwner)
	if err != nil {
		return nil, nil, err
	}
	if !anyExists(f) {
		return nil, nil, problem.New(problem.NotFound, fmt.Sprintf("Database %q does not exist.", name))
	}
	pf := evaluateAdoption(f, &req)
	if len(refusals(pf)) > 0 {
		return nil, nil, refusedProblem(pf)
	}
	if un := unacknowledged(pf, req.Acknowledge); len(un) > 0 {
		fe := make([]problem.FieldError, len(un))
		for i, c := range un {
			fe[i] = field("/acknowledge", "the warning "+c+" is not acknowledged", "not_acknowledged")
		}
		return nil, nil, problem.Validation("The adoption has warnings that must be acknowledged: list their codes in acknowledge.", fe...)
	}
	self := f.Insp[f.Self]
	p := adoptParams{Name: name, Request: req, Actor: actor, OwnerBefore: self.Owner, LedgerMode: "off", DigestSeconds: digest, Preflight: pf, Acknowledge: req.Acknowledge}
	if newOwner != "" && newOwner != self.Owner {
		p.Owner = newOwner
	}
	if mode == "optIn" || self.LedgerPresent {
		p.LedgerMode = "optIn"
		p.InstallLedger = !self.LedgerPresent
	}
	if r := req.Replication; r != nil && r.Durability != "" {
		p.Durability = r.Durability
		p.Recorded = r.Durability
	} else if lv, ok := durabilityOfGUC(self.SyncCommit); ok {
		p.Recorded = lv
	} else {
		return nil, nil, problem.Validation("The adoption request is invalid.", field("/replication/durability", "is required: synchronous_commit of the database has a value that is none of async, sync or syncApply", "required"))
	}
	p.Fingerprints = map[string]string{f.Self: self.Fingerprint}
	for _, s := range f.Order[1:] {
		if f.Insp[s].Exists {
			p.Servers = append(p.Servers, s)
			p.Fingerprints[s] = f.Insp[s].Fingerprint
		}
	}
	ledgerAfter := "absent"
	if self.LedgerPresent || p.InstallLedger {
		ledgerAfter = "present"
	}
	ledgerBefore := "absent"
	if self.LedgerPresent {
		ledgerBefore = "present"
	}
	det := map[string]any{"database": name, "ownerBefore": p.OwnerBefore, "ownerAfter": adoptFirst(p.Owner, p.OwnerBefore), "encoding": self.Encoding,
		"lcCollate": self.LcCollate, "lcCtype": self.LcCtype, "ledgerBefore": ledgerBefore, "ledgerAfter": ledgerAfter, "ledgerVersion": self.LedgerVersion,
		"durabilityAfter": p.Recorded, "acknowledged": req.Acknowledge, "checks": countBySeverity(pf)}
	if self.LedgerChainID != "" {
		det["chainIdPrefix"] = firstChars(self.LedgerChainID, 8)
	}
	return p, det, nil
}

func adoptFirst(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func firstChars(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func countBySeverity(p api.DatabaseAdoptionPreflight) map[string]int {
	m := map[string]int{api.AdoptionRefuse: 0, api.AdoptionWarn: 0, api.AdoptionInfo: 0}
	for _, c := range p.Checks {
		m[c.Severity]++
	}
	return m
}

// ------------------------------------------------------------------ the task

// adoptDefinition is the definition of the task database.adopt. Every step is idempotent. No step creates or drops a database or touches data.
func (o *Ops) adoptDefinition() task.Definition {
	return task.Definition{Kind: KindDatabaseAdopt, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
		p, err := rawInput[adoptParams](in)
		if err != nil {
			return nil, err
		}
		steps := []task.Step{{Name: "Check the database again", Run: o.stepAdoptCheck}}
		if p.Owner != "" {
			steps = append(steps, task.Step{Name: "Change the owner", Run: o.stepAdoptOwner})
			steps = append(steps, o.adoptPerServer(p.Servers, "Change the owner on server %s", o.stepAdoptOwnerOn)...)
		}
		if p.InstallLedger {
			steps = append(steps, task.Step{Name: "Install the ledger", Run: o.stepAdoptLedger})
			steps = append(steps, o.adoptPerServer(p.Servers, "Install the ledger on server %s", o.stepAdoptLedgerOn)...)
		}
		if p.Durability != "" {
			steps = append(steps, task.Step{Name: "Set the durability", Run: o.stepAdoptDurability})
			steps = append(steps, o.adoptPerServer(p.Servers, "Set the durability on server %s", o.stepAdoptDurabilityOn)...)
		}
		return append(steps, task.Step{Name: "Register the database", Run: o.stepAdoptRegister}), nil
	}}
}

// stepAdoptCheck reads every server again and runs the checks again: the preflight is a statement about a moment.
func (o *Ops) stepAdoptCheck(ctx context.Context, env *task.Env) error {
	p, err := inputOf[adoptParams](env.Task)
	if err != nil {
		return err
	}
	// the busy test of the preflight sees this very task (it is running), so it is not asked here: the exclusion of the system database did that at the start
	f, err := o.gatherAdoption(ctx, p.Name, p.Owner)
	if err != nil {
		return err
	}
	f.Busy, f.MixedTarget = "", ""
	// every server that has the database must have a recorded fingerprint, and it must still be the one that answers
	for _, s := range append([]string{o.ServerHost}, p.Servers...) {
		want, got := p.Fingerprints[s], f.Insp[s]
		if want == "" || got.Fingerprint == "" {
			return &adoptChangedError{server: s, msg: "no fingerprint of the instance of server " + s + ": start the adoption again"}
		}
		if got.Fingerprint != want {
			return &adoptChangedError{server: s}
		}
	}
	pf := evaluateAdoption(f, &p.Request)
	if un := unacknowledged(pf, p.Acknowledge); len(un) > 0 {
		return fmt.Errorf("the database changed since the request: a warning that was not acknowledged appeared: %s", strings.Join(un, ", "))
	}
	if rs := refusals(pf); len(rs) > 0 {
		codes := make([]string, len(rs))
		for i, c := range rs {
			codes[i] = c.Code
		}
		return fmt.Errorf("the database changed since the request: %s", strings.Join(codes, ", "))
	}
	return nil
}

func (o *Ops) stepAdoptOwner(ctx context.Context, env *task.Env) error {
	p, err := inputOf[adoptParams](env.Task)
	if err != nil {
		return err
	}
	if err := o.adoptGuard(ctx, p, ""); err != nil {
		return err
	}
	// as the signed-in role: PostgreSQL decides (the same as updateDatabase)
	return wrap(o.asRole(ctx, "postgres", p.Actor, func(tx pgx.Tx) error {
		if ok, err := dbExists(ctx, tx, p.Name); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("the database %s is not on this server", p.Name)
		}
		return run(ctx, tx, stmt().Text("ALTER DATABASE").ID(sqlx.MustIdent(p.Name)).Text("OWNER TO").ID(sqlx.MustIdent(p.Owner)))
	}))
}

func (o *Ops) stepAdoptOwnerOn(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[adoptParams](env.Task)
	if err != nil {
		return err
	}
	return o.Fanout.Apply(ctx, server, ApplyAdoptOwner, adoptApply{Name: p.Name, Owner: p.Owner})
}

func (o *Ops) stepAdoptLedger(ctx context.Context, env *task.Env) error {
	p, err := inputOf[adoptParams](env.Task)
	if err != nil {
		return err
	}
	if err := o.adoptGuard(ctx, p, ""); err != nil {
		return err
	}
	return o.installLedger(ctx, p.Name)
}

func (o *Ops) stepAdoptLedgerOn(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[adoptParams](env.Task)
	if err != nil {
		return err
	}
	return o.Fanout.Apply(ctx, server, ApplyAdoptLedger, adoptApply{Name: p.Name})
}

func (o *Ops) stepAdoptDurability(ctx context.Context, env *task.Env) error {
	p, err := inputOf[adoptParams](env.Task)
	if err != nil {
		return err
	}
	if err := o.adoptGuard(ctx, p, ""); err != nil {
		return err
	}
	return o.setDurabilityOf(ctx, p.Name, p.Durability)
}

func (o *Ops) stepAdoptDurabilityOn(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[adoptParams](env.Task)
	if err != nil {
		return err
	}
	return o.Fanout.Apply(ctx, server, ApplyAdoptDurability, adoptApply{Name: p.Name, Durability: p.Durability})
}

// setDurabilityOf sets the durability of an existing database on this server (ALTER DATABASE ... SET synchronous_commit).
func (o *Ops) setDurabilityOf(ctx context.Context, name, level string) error {
	return wrap(o.asService(ctx, "postgres", func(tx pgx.Tx) error {
		if ok, err := dbExists(ctx, tx, name); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("the database %s is not on this server", name)
		}
		return o.setDurability(ctx, tx, name, level)
	}))
}

// installLedger installs kingres_ledger in an existing database of this server, and nothing else of the extensions of F9 (the analytics extensions are installed by
// the operation that needs them). The trust check of the schema comes first and the extension is checked again after it is made. The chain begins here: its
// identity is made by CREATE EXTENSION (a new one, never the identity of a copy).
func (o *Ops) installLedger(ctx context.Context, db string) error {
	if protectedDB[db] || !dbNameRE.MatchString(db) {
		return errors.New("this database name cannot be adopted")
	}
	fc, ok := o.Service.(ForeignConnector)
	if !ok {
		return problem.New(problem.UnsupportedOp, "This server cannot open a connection with event triggers switched off; it cannot install the ledger in a database that was not made by the control plane.")
	}
	// event triggers off in the startup parameters: the CREATE EXTENSION below would fire a DDL trigger of the database as the superuser
	c, err := fc.ForeignConn(ctx, db)
	if err != nil {
		var pe interface{ SQLState() string }
		if errors.As(err, &pe) && pe.SQLState() == "3D000" {
			return fmt.Errorf("the database %s is not on this server", db) // an adoption that expects it here has failed
		}
		return connectProblem(err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	// the checks of the preflight again, on this connection, right before the install: what was true when the request was made may not be true now
	if err := adoptTrustAgain(ctx, c); err != nil {
		return err
	}
	if err := extguard.PreInstallExtension(ctx, c, extguard.Ledger); err != nil {
		return err
	}
	if _, err := c.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS kingres_ledger"); err != nil {
		return fmt.Errorf("installing kingres_ledger: %w", err)
	}
	return requireExt(ctx, c, extguard.Ledger)
}

// stepAdoptRegister is the commit point: the rows of the system database, in one transaction. A repeat changes nothing and fails if the stored values are not the request's.
func (o *Ops) stepAdoptRegister(ctx context.Context, env *task.Env) error {
	p, err := inputOf[adoptParams](env.Task)
	if err != nil {
		return err
	}
	owner := adoptFirst(p.Owner, p.OwnerBefore)
	// Before the commit: what the earlier steps did is read again, on every server that has the database, and the task fails when it is not as it was asked
	// (a failover or a restore may have changed the primary under a step; nothing is registered on a state that nobody checked).
	chain, err := o.verifyAdopted(ctx, env, p)
	if err != nil {
		return err
	}
	pre, err := json.Marshal(p.Preflight.Checks)
	if err != nil {
		return err
	}
	ack := p.Acknowledge
	if ack == nil {
		ack = []string{}
	}
	defer o.adoptList.drop() // after the commit: the list is read again
	return wrap(o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO kingres_cp.database_setting
			(database_name, sharding_enabled, bucket_count, durability, ledger_mode, ledger_digest_interval, created_by)
			VALUES ($1, false, NULL, $2, $3, $4, $5) ON CONFLICT (database_name) DO NOTHING`, p.Name, p.Recorded, p.LedgerMode, p.DigestSeconds, p.Actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			// registered before: by an earlier run of this step (the same values), or by somebody else (a refusal)
			var dur, mode string
			var digest int
			if err := tx.QueryRow(ctx, `SELECT durability, ledger_mode, ledger_digest_interval FROM kingres_cp.database_setting WHERE database_name = $1`, p.Name).Scan(&dur, &mode, &digest); err != nil {
				return err
			}
			if dur != p.Recorded || mode != p.LedgerMode || digest != p.DigestSeconds {
				return errors.New("the database was registered meanwhile with other settings")
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO kingres_cp.database_adoption
			(database_name, adopted_by, task_id, preflight, acknowledged, ledger_chain_id, owner_before, owner_after)
			VALUES ($1, $2, $3, $4, $5, CASE WHEN $6 = '' THEN NULL ELSE pg_catalog.decode($6, 'hex') END, $7, $8) ON CONFLICT (database_name) DO NOTHING`,
			p.Name, p.Actor, env.Task.ID, pre, ack, chain, p.OwnerBefore, owner)
		return err
	}))
}

// ------------------------------------------------------------------ the other servers

// applyAdopt runs one of the kinds of an adoption on this server (ApplyLocal). The parameters are structured values.
func (o *Ops) applyAdopt(ctx context.Context, kind string, raw json.RawMessage) error {
	var p adoptApply
	if err := strictJSON(raw, &p); err != nil {
		return err
	}
	if !dbNameRE.MatchString(p.Name) || protectedDB[p.Name] {
		return errors.New("this database name cannot be adopted")
	}
	switch kind {
	case ApplyAdoptOwner:
		if _, err := sqlx.NewIdent(p.Owner); err != nil {
			return errors.New("the owner is not a valid role name")
		}
		// the service role: the signed-in role passed PostgreSQL's checks on the leader
		return wrap(o.asService(ctx, "postgres", func(tx pgx.Tx) error {
			if ok, err := dbExists(ctx, tx, p.Name); err != nil {
				return err
			} else if !ok {
				return fmt.Errorf("the database %s is not on this server", p.Name)
			}
			return run(ctx, tx, stmt().Text("ALTER DATABASE").ID(sqlx.MustIdent(p.Name)).Text("OWNER TO").ID(sqlx.MustIdent(p.Owner)))
		}))
	case ApplyAdoptLedger:
		return o.installLedger(ctx, p.Name)
	case ApplyAdoptDurability:
		return o.setDurabilityOf(ctx, p.Name, p.Durability)
	}
	return fmt.Errorf("unknown operation kind %q", kind)
}

// textNotManaged is the sentence that the operations which read the registry row answer for a database that has none.
func textNotManaged(db string) string {
	return "This database is not managed by the control plane; adopt it (POST /databases/" + db + "/adopt), then repeat the request."
}

// ledgerNotEnabled is the answer of the operations that need the ledger in a database that has none: for a database that the control plane does not manage, the
// sentence that points to the adoption (the ledger is turned on after it, by PATCH /databases/{name}); for a managed database, the ledger is simply not on.
func (o *Ops) ledgerNotEnabled(ctx context.Context, db string) error {
	managed := true
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.database_setting WHERE database_name = $1)`, db).Scan(&managed)
	})
	if err == nil && !managed {
		return problem.New(problem.Conflict, textNotManaged(db))
	}
	return problem.New(problem.Conflict, "The ledger is not enabled on this database.")
}
