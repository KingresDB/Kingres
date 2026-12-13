// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"errors"
	"slices"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// ApplyTransferAccess makes the transfer rules (phase 24, the replication roles of the outgoing transfers) of every instance that holds the rules of this server the
// given set, writes pg_hba.conf from them and the network rules given, and reloads when something changed. The standbys of this server copy the text and the record
// from the instance they take their rules from (instance.Manager.SyncAccess), so a promoted standby keeps the rules. A set that is what the instance already holds
// writes and reloads nothing, so the leader may send it again at every pass of its keeper (that is how a server that was added, or restored, gets the rules).
func (s *Service) ApplyTransferAccess(ctx context.Context, set instance.TransferRules, rules []api.NetworkAccessRule, tlsRequired bool) error {
	if !s.Enabled() || !s.mgr.Exists(NodeID) {
		return errors.New("this server has no instance")
	}
	if err := set.Validate(); err != nil {
		return err
	}
	changed := false
	for _, id := range s.ruleIDs() {
		cur, err := s.mgr.Transfer(id)
		if err == nil && s.mgr.TransferDamaged(id) == nil && slices.Equal(cur.Rules, set.Rules) {
			continue
		}
		if err := s.mgr.SetTransfer(id, set); err != nil {
			return err
		}
		if err := s.mgr.WriteHBA(id, HBARules(rules), tlsRequired); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return s.reloadAll(ctx)
}

// TransferAddressesTurnedAway says which of the networks the rules of this server would not admit the role of an outgoing transfer from (the preflight of the
// start), under the network rules given and the node rules of the instance that holds the rules of this server.
func (s *Service) TransferAddressesTurnedAway(rules []api.NetworkAccessRule, tlsRequired bool, database string, addrs []string) ([]string, error) {
	if !s.Enabled() || !s.mgr.Exists(NodeID) {
		return nil, errors.New("this server has no instance")
	}
	trust, err := s.mgr.Trust(s.AccessSourceID())
	if err != nil {
		return nil, err
	}
	return instance.TargetAddressesTurnedAway(HBARules(rules), tlsRequired, trust, database, addrs)
}
