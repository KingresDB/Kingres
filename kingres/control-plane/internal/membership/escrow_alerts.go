// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
)

// The alerts about the key of the certificate authority (issue 123). The escrow of the key is the operator's choice and stays off
// until switched on (ha-phase5-part2.md, section 3.4.1); a cluster of more than one server is told before a failover that a new
// manager leader would have no key, and how to switch the escrow on.

const (
	// AlertCANotEscrowed says that no server but the manager leader holds a copy of the CA key.
	AlertCANotEscrowed = "certificateAuthorityNotEscrowed"
	// alertCAUnavailable is raised by the failover of the map group (mapgroup.AlertAuthority) on a new leader without the key.
	alertCAUnavailable = "certificateAuthorityUnavailable"
)

// EscrowRemedy is what an operator does about AlertCANotEscrowed.
const EscrowRemedy = "Switch the escrow of the CA key on: \"kingres-cli ca-escrow set --enabled\" (setCaEscrow), or in the console under Security, Certificates. " +
	"A sealed copy of the key is then kept on every server that hosts a ready standby of the map group; those servers must be as trusted as the manager leader."

// escrowConditions is the condition that the cluster shows now: nil when there is nothing to say. others is the number of active
// members besides this server, current the number of them that hold the newest copy.
func escrowConditions(others, current int, enabled, autoFailover bool) []monitor.Condition {
	if others == 0 {
		return nil
	}
	cond := monitor.Condition{Kind: AlertCANotEscrowed, Severity: "warning", Subject: "cluster"}
	switch {
	case !enabled:
		lead := "The escrow of the key of the certificate authority is off: after a failover of the manager leader the new leader cannot issue, renew or revoke certificates. "
		if autoFailover {
			lead = "Automatic failover is on and the escrow of the key of the certificate authority is off: after a failover of the manager leader the new leader cannot issue, renew or revoke certificates. "
		} else {
			cond.Severity = "info"
		}
		cond.Message = lead + EscrowRemedy
	case current == 0:
		cond.Message = "The escrow of the key of the certificate authority is on, but no server holds a current copy yet: a new manager leader would have no key. " +
			"A copy goes to every server that hosts a ready standby of the map group; check the standbys (kingres-cli cluster topology) and \"kingres-cli ca-escrow show\"."
	default:
		return nil
	}
	return []monitor.Condition{cond}
}

// ReconcileEscrowAlerts raises or clears AlertCANotEscrowed, and clears certificateAuthorityUnavailable once this server holds the
// key (an operator restored it: nothing else closed that alert). It does nothing on a server that is not the manager leader.
func (m *Manager) ReconcileEscrowAlerts(ctx context.Context) error {
	if m.Leaders != nil {
		lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		id, err := m.Leaders.Get(lctx)
		cancel()
		if err != nil || id != m.Self {
			return nil
		}
	}
	m.escrow.mu.Lock()
	st, err := m.escrowStatusNow()
	m.escrow.mu.Unlock()
	if err != nil {
		return err
	}
	if !st.HoldsKey {
		// certificateAuthorityUnavailable says it; this alert would only repeat it.
		return m.writeEscrowAlerts(ctx, nil, map[string]bool{AlertCANotEscrowed: true})
	}
	others, err := m.escrowActiveServers(ctx)
	if err != nil {
		return err
	}
	current := 0
	for _, r := range st.Recipients {
		if r.State == "current" {
			current++
		}
	}
	auto, err := m.autoFailoverOn(ctx)
	if err != nil {
		return err
	}
	return m.writeEscrowAlerts(ctx, escrowConditions(len(others), current, st.Enabled, auto),
		map[string]bool{AlertCANotEscrowed: true, alertCAUnavailable: true})
}

func (m *Manager) autoFailoverOn(ctx context.Context) (on bool, err error) {
	if m.escrowAutoFailover != nil {
		return m.escrowAutoFailover(ctx)
	}
	err = m.sys(ctx, func(c *pgx.Conn) error {
		var raw []byte
		err := c.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = 'autoFailover.enabled'`).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &on)
	})
	return on, err
}

func (m *Manager) writeEscrowAlerts(ctx context.Context, conds []monitor.Condition, evaluated map[string]bool) error {
	if m.escrowAlerts != nil {
		return m.escrowAlerts(ctx, conds, evaluated)
	}
	return m.sys(ctx, func(c *pgx.Conn) error {
		return monitor.ReconcileScope(ctx, c, "cluster", conds, evaluated, time.Now())
	})
}
