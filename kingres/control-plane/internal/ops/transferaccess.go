// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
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
	return o.applyTransferSet(ctx, set, cur.Rules, cur.TLSRequired)
}

// transferFanOutTimeout bounds the whole of one apply of the set (this server and every other one, at the same time): the callers hold the mutex of the leader while it
// runs (the start, the end and the pass of the keeper of a transfer), so a server that does not answer must cost them this long and no longer. A server that did not answer
// in time is named in the error and is tried again by the next pass of the keeper. A variable so that a test can shorten it.
var transferFanOutTimeout = 45 * time.Second

// networkRulesNow reads the network rules as they are stored now; the servers call it inside the lock of the rules of an instance (cluster.NetworkRules).
func (o *Ops) networkRulesNow(ctx context.Context) ([]api.NetworkAccessRule, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cur, err := o.GetNetworkAccess(ctx)
	return cur.Rules, cur.TLSRequired, err
}

// applyTransferSet applies the set to this server and every other one. rules is what the servers that are older than this build take from the request; this build
// reads the network rules itself, inside the lock of the rules of the instance, at the moment of the write. The servers are asked at the same time and the whole is bounded
// by transferFanOutTimeout.
func (o *Ops) applyTransferSet(ctx context.Context, set instance.TransferRules, rules []api.NetworkAccessRule, tlsRequired bool) error {
	ctx, cancel := context.WithTimeout(ctx, transferFanOutTimeout)
	defer cancel()
	var mu sync.Mutex
	var errs []error
	fail := func(err error) {
		mu.Lock()
		errs = append(errs, err)
		mu.Unlock()
	}
	var wg sync.WaitGroup
	if o.Local != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := o.Local.ApplyTransferAccess(ctx, set, o.networkRulesNow); err != nil {
				fail(fmt.Errorf("this server: %w", err))
			}
		}()
	}
	if o.Fanout != nil {
		// the read of the servers is not hidden (o.others logs and goes on alone): a set that was written to this server only must not look applied
		others, err := o.Fanout.Others(ctx)
		if err != nil {
			fail(fmt.Errorf("the other servers could not be read: %w", err))
		}
		for _, s := range others {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := o.Fanout.Apply(ctx, s.ID, ApplyTransferAccess, transferAccessApply{Transfer: set, Rules: rules, TLSRequired: tlsRequired}); err != nil {
					fail(fmt.Errorf("server %s: %w", s.ID, err))
				}
			}()
		}
	}
	// A call that ignores the context must not hold the caller: the wait ends with the context, and what has not answered is reported as it is.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		fail(fmt.Errorf("not every server answered within %s: %w", transferFanOutTimeout, ctx.Err()))
	}
	mu.Lock()
	defer mu.Unlock()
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
