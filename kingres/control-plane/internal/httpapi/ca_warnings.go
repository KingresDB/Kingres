// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The warnings of the cluster settings (issue 123): what a setting needs and does not have. They never refuse a change.

const (
	warnCaAutoFailover = "Automatic failover is on and the escrow of the key of the certificate authority is off: after a failover of the manager leader the new leader " +
		"cannot issue, renew or revoke certificates. Switch the escrow on: kingres-cli ca-escrow set --enabled (setCaEscrow)."
	warnCaManyServers = "The escrow of the key of the certificate authority is off: after a failover of the manager leader the new leader cannot issue, renew or " +
		"revoke certificates. Switch the escrow on before you need it: kingres-cli ca-escrow set --enabled (setCaEscrow)."
)

// addSettingsWarnings fills v.Warnings. What cannot be read gives no warning: the settings are still the answer.
func (s *Server) addSettingsWarnings(r *http.Request, v *api.ClusterSettings) {
	e, err := s.needEscrow()
	if err != nil {
		return
	}
	st, err := e.EscrowStatus(r.Context())
	if err != nil || st.Enabled || !st.HoldsKey {
		return
	}
	servers, err := s.deps.Store.Servers(r.Context())
	if err != nil || len(servers) < 2 {
		return
	}
	if v.AutoFailover.Enabled {
		v.Warnings = append(v.Warnings, warnCaAutoFailover)
		return
	}
	v.Warnings = append(v.Warnings, warnCaManyServers)
}
