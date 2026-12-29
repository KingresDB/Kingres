// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst

import (
	"encoding/json"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
)

// applyNetwork writes the network rules in force into the restored data directory of an instance, in place of those of its backup. The instance is stopped.
func (s *Server) applyNetwork(id int, n *restorestate.NetworkSnapshot) error {
	if n == nil {
		return nil
	}
	if s.Manager == nil {
		return fmt.Errorf("this server has no manager to write the access rules with")
	}
	rules := make([]api.NetworkAccessRule, len(n.Rules))
	for i, raw := range n.Rules {
		if err := json.Unmarshal(raw, &rules[i]); err != nil {
			return fmt.Errorf("network access rule %d of revision %d cannot be read: %w", i+1, n.Revision, err)
		}
	}
	return s.Manager.WriteHBA(id, cluster.HBARules(rules), n.TLSRequired)
}
