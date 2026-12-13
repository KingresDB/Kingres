// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// ApplyTransferAccess makes the transfer rules (phase 24, the replication roles of the outgoing transfers) of every instance that holds the rules of this server the
// given set, writes pg_hba.conf from them and the network rules given, and reloads when something changed. The standbys of this server copy the text and the record
// from the instance they take their rules from (instance.Manager.SyncAccess), so a promoted standby keeps the rules. A set that is what the instance already holds
// is written again (pg_hba.conf, idempotent) but reloaded only when the record changed or the last apply did not complete, so the leader may send it again at every pass
// of its keeper (that is how a server that was added, or restored, gets the rules, and how a write or a reload that failed is repaired). A set older than one that was
// applied (a late fan-out) is refused.
func (s *Service) ApplyTransferAccess(ctx context.Context, set instance.TransferRules, rules []api.NetworkAccessRule, tlsRequired bool) error {
	if !s.Enabled() || !s.mgr.Exists(NodeID) {
		return errors.New("this server has no instance")
	}
	if err := set.Validate(); err != nil {
		return err
	}
	return s.transfer.apply(set, transferOps{
		ids: s.ruleIDs(),
		holds: func(id int) bool {
			cur, err := s.mgr.Transfer(id)
			return err == nil && s.mgr.TransferDamaged(id) == nil && slices.Equal(cur.Rules, set.Rules)
		},
		set:    func(id int) error { return s.mgr.SetTransfer(id, set) },
		write:  func(id int) error { return s.mgr.WriteHBA(id, HBARules(rules), tlsRequired) },
		reload: func() error { return s.reloadAll(ctx) },
	})
}

// transferState is what ApplyTransferAccess remembers: the highest revision that was applied, and whether the last apply was completed.
type transferState struct {
	mu      sync.Mutex
	rev     int64
	settled bool
}

// transferOps are the actions of one apply on the instances of this server (a test replaces them).
type transferOps struct {
	ids    []int
	holds  func(id int) bool // the record of the instance already is the set
	set    func(id int) error
	write  func(id int) error
	reload func() error
}

func (st *transferState) apply(set instance.TransferRules, o transferOps) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	// A set older than one that was applied is a late call of a fan-out that another one has overtaken: applying it would bring back rules that were taken out, or take out
	// rules of a transfer that runs.
	if set.Revision < st.rev {
		return fmt.Errorf("the transfer rules of revision %d are older than revision %d that this server has applied", set.Revision, st.rev)
	}
	changed := !st.settled
	st.settled = false
	for _, id := range o.ids {
		if !o.holds(id) {
			if err := o.set(id); err != nil {
				return err
			}
			changed = true
		}
		// pg_hba.conf is written every time (the write is idempotent and cheap): a record that is right does not prove the file is, after a write or a reload that failed.
		if err := o.write(id); err != nil {
			return err
		}
	}
	if changed {
		if err := o.reload(); err != nil {
			return err
		}
	}
	st.settled = true
	st.rev = set.Revision
	return nil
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
