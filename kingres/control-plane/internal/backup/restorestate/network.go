// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restorestate

import "encoding/json"

// NetworkSnapshot is the network access rules in force when a restore began, as the system database stored them. A restored instance and a restored system database carry
// those of the backup and of the restore point; the restore puts these in their place before clients are let in.
type NetworkSnapshot struct {
	Revision    int64  `json:"revision"`
	TLSRequired bool   `json:"tlsRequired"`
	UpdatedBy   string `json:"updatedBy"`
	// Rules are the stored rules (kingres_cp.network_rule), in order.
	Rules []json.RawMessage `json:"rules"`
}
