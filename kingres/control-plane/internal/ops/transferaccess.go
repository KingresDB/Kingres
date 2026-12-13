// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// ApplyTransferAccess writes the access rules of the outgoing live transfers (the set of every transfer that is not over) into pg_hba.conf of every instance of
// every server and reloads them, by the same internal call as the network rules (the leader applies it here and asks each other server). The rules sit before the
// rules of the administrator. A server that cannot be reached is an error that names the server; the caller decides whether it is fatal (the start of a transfer
// stops, the removal is tried again by the keeper). An empty set removes the rules.
func (o *Ops) ApplyTransferAccess(ctx context.Context, set instance.TransferRules) error {
	if err := set.Validate(); err != nil {
		return err
	}
	cur, err := o.GetNetworkAccess(ctx)
	if err != nil {
		return err
	}
	var errs []error
	if o.Local != nil {
		if err := o.Local.ApplyTransferAccess(ctx, set, cur.Rules, cur.TLSRequired); err != nil {
			errs = append(errs, fmt.Errorf("this server: %w", err))
		}
	}
	if o.Fanout != nil {
		for _, s := range o.others(ctx) {
			if err := o.Fanout.Apply(ctx, s.ID, ApplyTransferAccess, transferAccessApply{Transfer: set, Rules: cur.Rules, TLSRequired: cur.TLSRequired}); err != nil {
				errs = append(errs, fmt.Errorf("server %s: %w", s.ID, err))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("the access rules of the transfers could not be applied everywhere: %w", errors.Join(errs...))
	}
	return nil
}

// TransferAddressesTurnedAway is the question of the preflight of a start: which of the target networks would the access rules of this server not admit the login of the
// transfer from.
func (o *Ops) TransferAddressesTurnedAway(ctx context.Context, database string, addrs []string) ([]string, error) {
	if o.Local == nil {
		return nil, nil
	}
	cur, err := o.GetNetworkAccess(ctx)
	if err != nil {
		return nil, err
	}
	return o.Local.TransferAddressesTurnedAway(cur.Rules, cur.TLSRequired, database, addrs)
}
