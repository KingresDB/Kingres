// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// The access rules of the outgoing transfers (phase 24, design section 14): the role of a transfer is admitted to its database from the addresses of the target and
// from nowhere else. The rows of live_transfer_access are the truth; the set of the rows of the transfers that are not over is what every instance of every server
// writes into pg_hba.conf, before the rules of the administrator. Three paths bring it there: the step prepare.rules (the start), the steps that end a transfer
// (finish.rules, abandon.access), and the pass of the keeper, which also covers a transfer that ended any other way (expiry, failure), a server that was added
// later and a leader that died between the row and the apply.

// liveAccess is what the access rules need: the rows, and the call that applies a set to the servers.
type liveAccess struct {
	store livetransfer.AccessStore
	// apply writes the set to every instance of every server (ops.Ops.ApplyTransferAccess).
	apply func(ctx context.Context, set instance.TransferRules) error
	log   *slog.Logger
	// st serialises Put, Remove and the pass of the keeper (a pass that read the set before a Put must not apply it after) and remembers whether the last apply failed.
	st *accessState
}

// accessState is shared by the copies of liveAccess.
type accessState struct {
	mu    sync.Mutex
	dirty bool // the last apply failed, or none was made yet: the keeper applies the set even when the switch is off
}

func newAccessState() *accessState { return &accessState{dirty: true} }

// lock takes the lock of the state (a nil state is none) and returns what releases it.
func (a liveAccess) lock() func() {
	if a.st == nil {
		return func() {}
	}
	a.st.mu.Lock()
	return a.st.mu.Unlock
}

// applySet applies the set and notes whether it worked. The lock is held by the caller.
func (a liveAccess) applySet(ctx context.Context, set instance.TransferRules) error {
	err := a.apply(ctx, set)
	if a.st != nil {
		a.st.dirty = err != nil
	}
	return err
}

// Needed says whether the keeper has to pass although the switch is off and no transfer is active: rows of transfers that are not over, or a set that was not applied.
func (r *accessReconciler) Needed(ctx context.Context) (bool, error) {
	defer r.lock()()
	if r.st != nil && r.st.dirty {
		return true, nil
	}
	set, err := r.store.Set(ctx)
	return len(set.Rules) > 0, err
}

// Put records the rules of a transfer and applies the set: a start whose rules cannot be applied everywhere stops (nothing was made on the groups yet).
func (a liveAccess) Put(ctx context.Context, records livetransfer.Records, id int64) error {
	defer a.lock()()
	var db string
	var opts []byte
	err := records.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT database_name, options FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&db, &opts)
	})
	if err != nil {
		return err
	}
	var o struct {
		Acknowledge     []string `json:"acknowledge"`
		TargetAddresses []string `json:"targetAddresses"`
	}
	if err := json.Unmarshal(opts, &o); err != nil {
		return errors.New("the request of the transfer cannot be read")
	}
	rules, role, err := livetransfer.AccessRulesOf(id, db, o.TargetAddresses, o.Acknowledge)
	if err != nil {
		return err
	}
	if err := a.store.Put(ctx, id, role, rules); err != nil {
		return err
	}
	set, err := a.store.Set(ctx)
	if err != nil {
		return err
	}
	return a.applySet(ctx, set)
}

// Remove takes the row of a transfer away and applies the set. It never fails the step: the transfer is being torn down, the role is set NOLOGIN by the next step, and
// the pass of the keeper applies the set again until every server has it.
func (a liveAccess) Remove(ctx context.Context, id int64) error {
	defer a.lock()()
	if err := a.store.Delete(ctx, id); err != nil {
		return err
	}
	set, err := a.store.Set(ctx)
	if err != nil {
		if a.st != nil {
			a.st.dirty = true
		}
		return err
	}
	if err := a.applySet(ctx, set); err != nil && a.log != nil {
		a.log.Warn("the access rules of a transfer were taken out of the rows but not yet from every server; the keeper tries again", "transfer", id, "error", err)
	}
	return nil
}

// accessReconciler is the pass of the keeper.
type accessReconciler struct {
	liveAccess
	records livetransfer.Records
	// audit reports a finding to the audit log (nil: only the log).
	audit func(ctx context.Context, action string, details map[string]any)
}

// Pass applies the set of the rows to every server (every time: an instance that holds it already reloads nothing) and reports the transfers that run without rules.
func (r *accessReconciler) Pass(ctx context.Context) error {
	unlock := r.lock()
	set, err := r.store.Set(ctx)
	var aerr error
	if err == nil {
		aerr = r.applySet(ctx, set)
	}
	unlock()
	if err != nil {
		return err
	}
	if err := r.reportLegacy(ctx); err != nil && r.log != nil {
		r.log.Warn("reading the transfers that run without access rules", "error", err)
	}
	return aerr
}

const legacyReportedKey = "livetransfer.access.reported"

// reportLegacy names, once per transfer, an active transfer that has no access rules: it was started by 0.4.0, which wrote none, so its role is admitted from every
// address that the rules of the administrator admit. It is not stopped (the owner's decision); the administrator can abandon it and start it again with the addresses.
func (r *accessReconciler) reportLegacy(ctx context.Context) error {
	var ids []int64
	var dbs []string
	err := r.records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.transfer_id, t.database_name FROM kingres_cp.live_transfer t
			WHERE t.direction = 'out' AND t.state = ANY ($1) AND NOT EXISTS (SELECT 1 FROM kingres_cp.live_transfer_access a WHERE a.transfer_id = t.transfer_id)
			ORDER BY t.transfer_id`, []string{livetransfer.StateCopying, livetransfer.StateStreaming, livetransfer.StateWaitingTarget, livetransfer.StateCutover, livetransfer.StateFinishing})
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var db string
			if err := rows.Scan(&id, &db); err != nil {
				return err
			}
			ids, dbs = append(ids, id), append(dbs, db)
		}
		return rows.Err()
	})
	if err != nil || len(ids) == 0 {
		return err
	}
	var fresh []int
	err = r.records.Run(ctx, func(tx pgx.Tx) error {
		var raw []byte
		seen := map[int64]bool{}
		if err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1 FOR UPDATE`, legacyReportedKey).Scan(&raw); err == nil {
			var old []int64
			if json.Unmarshal(raw, &old) == nil {
				for _, id := range old {
					seen[id] = true
				}
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		fresh = fresh[:0]
		for i, id := range ids {
			if !seen[id] {
				fresh = append(fresh, i)
				seen[id] = true
			}
		}
		if len(fresh) == 0 {
			return nil
		}
		all := make([]int64, 0, len(seen))
		for id := range seen {
			all = append(all, id)
		}
		sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
		b, _ := json.Marshal(all)
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2::jsonb) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, legacyReportedKey, string(b))
		return err
	})
	if err != nil {
		return err
	}
	for _, i := range fresh {
		msg := fmt.Sprintf("transfer %d of database %q was started without target addresses (before 0.4.1): its replication login is admitted from every address that the network rules admit; abandon it and start it again with targetAddresses to limit it", ids[i], dbs[i])
		if r.log != nil {
			r.log.Warn(msg, "transfer", ids[i])
		}
		if r.audit != nil {
			r.audit(ctx, "liveTransfer.accessUnlimited", map[string]any{"transferId": ids[i], "databaseName": dbs[i]})
		}
	}
	return nil
}
