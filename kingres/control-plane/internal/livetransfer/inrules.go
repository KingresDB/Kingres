// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The access rule of an incoming transfer (design section 14, phase 24, trial V4 item e): the role of the person who asked for the transfer is refused every login
// to the private database, over TLS and without, so that the database is written by the router's node sessions and by nobody else. The rule is generated, applied on
// every server and removed per transfer; it is journalled before it is made (rule R13) as an object of the side cluster and the kind access_rule.

// SideCluster and KindAccessRule are the side and kind of the journal record of the rule.
const (
	SideCluster    = "cluster"
	KindAccessRule = "access_rule"
)

// InRulePlan is the rule of one incoming transfer.
type InRulePlan struct {
	TransferID int64
	Role       string // the requesting role
	Database   string // the private database
	Rule       instance.TransferRule
}

// Object is the journal record of the rule: its name is the database and the role, which is what the rule names.
func (p InRulePlan) Object() Object {
	return Object{Side: SideCluster, Kind: KindAccessRule, Name: p.Database + "/" + p.Role, Group: -1}
}

// PlanInRules checks the names and returns the plan. A role or database that pg_hba.conf cannot carry, a keyword, the service role or a role of the cluster's own
// (kingres_xfer_*) is refused here, before anything is recorded.
func PlanInRules(id int64, requestingRole, privateDB string) (InRulePlan, error) {
	if id < 1 {
		return InRulePlan{}, fmt.Errorf("%w: no transfer id", ErrPlan)
	}
	if strings.HasPrefix(requestingRole, "kingres_") {
		return InRulePlan{}, fmt.Errorf("%w: the requesting role is a role of the cluster's own", ErrPlan)
	}
	r := instance.RejectTransferRule(privateDB, requestingRole)
	if err := (instance.TransferRules{Rules: []instance.TransferRule{r}}).Validate(); err != nil {
		return InRulePlan{}, fmt.Errorf("%w: the access rule cannot be written: %v", ErrPlan, err)
	}
	return InRulePlan{TransferID: id, Role: requestingRole, Database: privateDB, Rule: r}, nil
}

// InRuleStore keeps the rules of the transfers of the cluster in the system database.
type InRuleStore interface {
	// Put records the rule of the transfer (the same rule again changes nothing) and returns the whole set of transfer rules of the cluster with its new revision.
	Put(ctx context.Context, p InRulePlan) (instance.TransferRules, error)
	// Delete removes the rule of the transfer (none: nothing) and returns the set.
	Delete(ctx context.Context, id int64) (instance.TransferRules, error)
}

// RuleApplier writes a set of transfer rules on every server of the cluster: records it in every instance (Manager.SetTransfer), rewrites pg_hba.conf with the
// network rules as they are and reloads. A set that is applied again changes nothing. An error names the servers that could not be reached.
type RuleApplier interface {
	ApplyTransferRules(ctx context.Context, set instance.TransferRules) error
}

// ApplyInRules records the rule as planned, stores it, applies the set on every server and marks the record created. Run again after a crash it finishes the same work.
func ApplyInRules(ctx context.Context, j Journal, st InRuleStore, ap RuleApplier, p InRulePlan) error {
	objs, err := j.Objects(ctx)
	if err != nil {
		return err
	}
	for _, o := range objs {
		if o.key() == p.Object().key() && o.State == ObjCreated {
			return nil
		}
	}
	o := p.Object()
	o.State = ObjPlanned
	if err := j.Plan(ctx, o); err != nil {
		return err
	}
	set, err := st.Put(ctx, p)
	if err != nil {
		return err
	}
	if err := ap.ApplyTransferRules(ctx, set); err != nil {
		return err
	}
	return j.Mark(ctx, o, ObjCreated)
}

// RemoveInRules removes the rule of the transfer from the store, applies the set without it on every server and marks the record dropped. It is idempotent, and
// it is safe for a transfer that never had a rule: the abandon calls it unconditionally. The record is closed only when every server has the set.
func RemoveInRules(ctx context.Context, j Journal, st InRuleStore, ap RuleApplier, id int64) error {
	set, err := st.Delete(ctx, id)
	if err != nil {
		return err
	}
	if err := ap.ApplyTransferRules(ctx, set); err != nil {
		return err
	}
	objs, err := j.Objects(ctx)
	if err != nil {
		return err
	}
	for _, o := range objs {
		if o.Side == SideCluster && o.Kind == KindAccessRule && o.State != ObjDropped {
			if err := j.Mark(ctx, o, ObjDropped); err != nil {
				return err
			}
		}
	}
	return nil
}

// RecordsInRules is InRuleStore over the system database: the rows of live_transfer_reject (migration 0060) and, besides them, the rows of the outgoing transfers
// (live_transfer_access, 0059), so that the set that is written is always the set of the whole cluster.
type RecordsInRules struct{ Records Records }

var _ InRuleStore = RecordsInRules{}

// Put implements InRuleStore.
func (s RecordsInRules) Put(ctx context.Context, p InRulePlan) (instance.TransferRules, error) {
	return s.change(ctx, func(tx pgx.Tx, rev int64) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_reject (transfer_id, role_name, database_name, revision) VALUES ($1, $2, $3, $4)
			ON CONFLICT (transfer_id) DO UPDATE SET role_name = EXCLUDED.role_name, database_name = EXCLUDED.database_name, revision = EXCLUDED.revision`,
			p.TransferID, p.Role, p.Database, rev)
		return err
	})
}

// Delete implements InRuleStore.
func (s RecordsInRules) Delete(ctx context.Context, id int64) (instance.TransferRules, error) {
	return s.change(ctx, func(tx pgx.Tx, _ int64) error {
		if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.live_transfer_reject WHERE transfer_id = $1`, id); err != nil {
			return err
		}
		if err := editList(ctx, tx, provedKey, id, false); err != nil {
			return err
		}
		return editList(ctx, tx, closedKey, id, false)
	})
}

// closedKey is the cluster setting that lists the incoming transfers whose private database is shut to every login (instance.TransferRule.Closed).
const closedKey = "livetransfer.in.closed"

// provedKey lists the incoming transfers whose rules have been proved on every server and whose logins that were under way then have ended.
const provedKey = "livetransfer.in.proved"

// Proved says whether SetProved was recorded for the transfer.
func (s RecordsInRules) Proved(ctx context.Context, id int64) (bool, error) {
	var out bool
	_, err := s.change(ctx, func(tx pgx.Tx, _ int64) error {
		have, err := readList(ctx, tx, provedKey)
		out = have[id]
		return err
	})
	return out, err
}

// SetProved records it.
func (s RecordsInRules) SetProved(ctx context.Context, id int64) error {
	_, err := s.change(ctx, func(tx pgx.Tx, _ int64) error { return editList(ctx, tx, provedKey, id, true) })
	return err
}

// Close records that the private database of the transfer is shut and returns the whole set. A transfer without a rule changes nothing.
func (s RecordsInRules) Close(ctx context.Context, id int64) (instance.TransferRules, error) {
	return s.change(ctx, func(tx pgx.Tx, _ int64) error { return editList(ctx, tx, closedKey, id, true) })
}

func readList(ctx context.Context, tx pgx.Tx, key string) (map[int64]bool, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return map[int64]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []int64
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil, errors.New("the list of the shut private databases cannot be read")
	}
	out := map[int64]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// editList adds the transfer to the list or takes it out. The caller holds the row of the revision, which orders the writers.
func editList(ctx context.Context, tx pgx.Tx, key string, id int64, shut bool) error {
	have, err := readList(ctx, tx, key)
	if err != nil {
		return err
	}
	if have[id] == shut {
		return nil
	}
	if shut {
		have[id] = true
	} else {
		delete(have, id)
	}
	ids := make([]int64, 0, len(have))
	for i := range have {
		ids = append(ids, i)
	}
	slices.Sort(ids)
	b, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2::jsonb) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, key, string(b))
	return err
}

func (s RecordsInRules) change(ctx context.Context, f func(tx pgx.Tx, rev int64) error) (instance.TransferRules, error) {
	var out instance.TransferRules
	err := s.Records.Run(ctx, func(tx pgx.Tx) error {
		var rev int64
		if err := tx.QueryRow(ctx, `UPDATE kingres_cp.live_transfer_access_revision SET revision = revision + 1 RETURNING revision`).Scan(&rev); err != nil {
			return err
		}
		if err := f(tx, rev); err != nil {
			return err
		}
		set, err := readRuleSet(ctx, tx, rev)
		out = set
		return err
	})
	return out, err
}

// readRuleSet is the set of the whole cluster, in a fixed order (the rows of the outgoing transfers, then the rejects, each by transfer id).
func readRuleSet(ctx context.Context, tx pgx.Tx, rev int64) (instance.TransferRules, error) {
	set := instance.TransferRules{Revision: rev}
	rows, err := tx.Query(ctx, `SELECT rules FROM kingres_cp.live_transfer_access ORDER BY transfer_id`)
	if err != nil {
		return set, err
	}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return set, err
		}
		var rs []instance.TransferRule
		if err := json.Unmarshal(raw, &rs); err != nil {
			rows.Close()
			return set, errors.New("a row of the access rules of the transfers cannot be read")
		}
		set.Rules = append(set.Rules, rs...)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return set, err
	}
	rejects, err := readRejects(ctx, tx)
	set.Rules = append(set.Rules, rejects...)
	return set, err
}

// RuleApplierFunc makes a function a RuleApplier (the wiring passes Ops.ApplyTransferRulesEverywhere).
type RuleApplierFunc func(ctx context.Context, set instance.TransferRules) error

// ApplyTransferRules implements RuleApplier.
func (f RuleApplierFunc) ApplyTransferRules(ctx context.Context, set instance.TransferRules) error {
	return f(ctx, set)
}

// Current reads the set of the whole cluster as it is now, without changing the revision: what a server that missed an application (a standby that was promoted since, a
// server that was down) needs to be given again.
func (s RecordsInRules) Current(ctx context.Context) (instance.TransferRules, error) {
	var out instance.TransferRules
	err := s.Records.Run(ctx, func(tx pgx.Tx) error {
		var rev int64
		if err := tx.QueryRow(ctx, `SELECT revision FROM kingres_cp.live_transfer_access_revision`).Scan(&rev); err != nil {
			return err
		}
		set, err := readRuleSet(ctx, tx, rev)
		out = set
		return err
	})
	return out, err
}

// readRejects is the reject rules of the incoming transfers, by transfer id. The set of the whole cluster is the allow rules of the outgoing transfers
// (live_transfer_access) followed by these; AccessStore.Set and readRuleSet both end with them, so whichever direction writes the set, it holds the rules of the other.
func readRejects(ctx context.Context, tx pgx.Tx) ([]instance.TransferRule, error) {
	closed, err := readList(ctx, tx, closedKey)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT role_name, database_name, transfer_id FROM kingres_cp.live_transfer_reject ORDER BY transfer_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []instance.TransferRule
	for rows.Next() {
		var role, db string
		var id int64
		if err := rows.Scan(&role, &db, &id); err != nil {
			return nil, err
		}
		r := instance.RejectTransferRule(db, role)
		r.Closed = closed[id]
		out = append(out, r)
	}
	return out, rows.Err()
}
