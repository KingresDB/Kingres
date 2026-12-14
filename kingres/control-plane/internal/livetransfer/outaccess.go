// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// AckWideTargetNetwork is the id of the acknowledgement of a target network wider than /24 (IPv4) or /64 (IPv6).
const AckWideTargetNetwork = "wide_target_network"

// AccessStore keeps the access rules of the outgoing transfers (the table live_transfer_access, one row per transfer) and reads them as the one set that every instance
// of the cluster writes into pg_hba.conf. The row of a transfer is written before the rules reach any instance and is removed before they are taken away, so that a
// leader that dies in between leaves a row that the next pass of the keeper applies or removes (the set that reaches the instances is always the rows of the transfers
// that are not over).
type AccessStore struct{ Records Records }

// Put records the rules of a transfer (replacing the earlier row) and counts a new revision of the set.
func (a AccessStore) Put(ctx context.Context, id int64, role string, rules []instance.TransferRule) error {
	raw, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	return a.Records.Run(ctx, func(tx pgx.Tx) error {
		var rev int64
		if err := tx.QueryRow(ctx, `UPDATE kingres_cp.live_transfer_access_revision SET revision = revision + 1 RETURNING revision`).Scan(&rev); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_access (transfer_id, role_name, rules, revision) VALUES ($1, $2, $3::jsonb, $4)
			ON CONFLICT (transfer_id) DO UPDATE SET role_name = EXCLUDED.role_name, rules = EXCLUDED.rules, revision = EXCLUDED.revision`, id, role, string(raw), rev)
		return err
	})
}

// Delete removes the row of a transfer (none is not an error) and counts a new revision when there was one.
func (a AccessStore) Delete(ctx context.Context, id int64) error {
	return a.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM kingres_cp.live_transfer_access WHERE transfer_id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			_, err = tx.Exec(ctx, `UPDATE kingres_cp.live_transfer_access_revision SET revision = revision + 1`)
		}
		return err
	})
}

// Set returns the rules of every transfer that is not over, in the order of the transfers, with the revision of the set. The rows of transfers that are over (finished,
// abandoned, failed or expired, whatever way they ended) are removed first, so that an expiry or a crash never leaves a rule behind.
func (a AccessStore) Set(ctx context.Context) (instance.TransferRules, error) {
	var out instance.TransferRules
	err := a.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM kingres_cp.live_transfer_access a USING kingres_cp.live_transfer t WHERE t.transfer_id = a.transfer_id AND t.state = ANY ($1)`, EndStates)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			if _, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer_access_revision SET revision = revision + 1`); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `SELECT revision FROM kingres_cp.live_transfer_access_revision`).Scan(&out.Revision); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT rules FROM kingres_cp.live_transfer_access ORDER BY transfer_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var rs []instance.TransferRule
			if err := json.Unmarshal(raw, &rs); err != nil {
				return errors.New("a row of the access rules of the transfers cannot be read")
			}
			out.Rules = append(out.Rules, rs...)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		// the reject rules of the incoming transfers belong to the same set (one record and one file serve both directions)
		rejects, err := readRejects(ctx, tx)
		out.Rules = append(out.Rules, rejects...)
		return err
	})
	if err != nil {
		return instance.TransferRules{}, err
	}
	return out, out.Validate()
}

// AccessRulesOf returns the rules that a transfer needs: the request's addresses (canonical networks, from the options of the record) become the rules of its role
// for its database. wide is whether the request acknowledged wide_target_network.
func AccessRulesOf(id int64, database string, addrs, acknowledged []string) ([]instance.TransferRule, string, error) {
	role, err := RoleName(id)
	if err != nil {
		return nil, "", err
	}
	nets, errs := instance.ParseTargetAddresses(addrs)
	if len(errs) > 0 {
		return nil, "", fmt.Errorf("the target addresses of the transfer are not valid: %s", errs[0].Message)
	}
	wide := false
	for _, a := range acknowledged {
		if a == AckWideTargetNetwork {
			wide = true
		}
	}
	rules, err := instance.TransferAccessRules(database, role, nets, wide)
	return rules, role, err
}
