// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsettings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The cluster settings of change data capture (phase 25, design section 15) are checked here: every value against the table of internal/cdcsettings, and the switch
// cdc.enabled against the rules of C1: it cannot go off while a mirror is active (409 mirror_active), and it cannot go on while a server lacks a sealed credential store
// (422 credential_seal_unavailable).

// cdcActiveStates are the states in which a mirror holds something on the source, the cluster or the target; the switch cannot go off while one is in them.
const cdcInactiveStates = `('draft', 'preflight', 'ready', 'stopped', 'finished', 'failed')`

// cdcValidate returns the values to store (by full key) and the problems, with the path of each field.
func cdcValidate(update map[string]json.RawMessage) (map[string]any, []problem.FieldError) {
	flat, ferrs := cdcsettings.Flatten(update)
	set, verrs := cdcsettings.Validate(flat)
	var errs []problem.FieldError
	for _, e := range append(ferrs, verrs...) {
		code := "out_of_range"
		if e.Field == "" {
			code = "required"
		}
		errs = append(errs, problem.FieldError{Field: cdcsettings.Path(e.Field), Message: e.Msg, Code: code})
	}
	return set, errs
}

// cdcSwitchOn decides a change of cdc.enabled to true before anything is stored.
func (o *Ops) cdcSwitchOn(ctx context.Context) error {
	if o.CdcCapability == nil {
		return nil
	}
	// The package of change data capture (Java and Debezium) is needed only by the Debezium source kinds, so the switch no longer asks for it (main-session decision of
	// 2026-12-12): the capability is checked where a mirror of such a kind is created or started (Runtime.RequireCapability). The sealed store is still asked for here.
	_, unsealed, err := o.CdcCapability(ctx)
	if err != nil {
		return err
	}
	if err := cdcsettings.CheckSwitchOn(nil, unsealed); err != nil {
		return problem.New(problem.CredentialSealUnavailable, err.Error())
	}
	return nil
}

// cdcGuardSwitchOff runs inside the transaction that writes cdc.enabled = false: it takes the lock that the start of a mirror takes, counts the mirrors in an active state and
// refuses (409 mirror_active) when there is one.
func cdcGuardSwitchOff(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('kingres_cdc_switch'))`); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.cdc_mirror WHERE state NOT IN `+cdcInactiveStates).Scan(&n); err != nil {
		return err
	}
	if err := cdcsettings.CheckSwitchOff(n); err != nil {
		return problem.New(problem.MirrorActive, err.Error())
	}
	return nil
}

// CdcAuditValues lists the names of the settings that an update stores, in order, for the audit event (no value is secret, but only the names and the new values of the
// request are recorded).
func CdcAuditValues(set map[string]any) map[string]any {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		out[k] = set[k]
	}
	return out
}
