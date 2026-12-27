// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transfer"
)

// door shuts the private database of the transfer to every login and proves it on every server (ops.IncomingDoor). Every step and pass that writes there, or reads
// the progress row, calls it first; it also shuts the database of a transfer that an earlier release started. A server that cannot be given the rules, or cannot be
// asked, holds the step, which is tried again.
//
// A failure that can pass by itself (a standby that is behind, a server that restarts) is tried again here for a while first: a step of the prepare that fails ends
// the transfer.
//
// Once per transfer, after the rules are proved, the step waits as long as a login may take (authentication_timeout): a session that a server began under the old
// rules is in by then, or gone, and is ended.
func (s liveInSteps) door(ctx context.Context, id int64, priv string) error {
	end := time.Now().Add(doorRetryFor)
	for {
		err := s.shutOnce(ctx, id, priv)
		var refused *transfer.Error
		if err == nil || (errors.As(err, &refused) && !refused.Retryable) || time.Now().After(end) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// doorRetryFor is how long one call of door tries again before it gives the failure to its step.
const doorRetryFor = 3 * time.Minute

func (s liveInSteps) shutOnce(ctx context.Context, id int64, priv string) error {
	rec, _, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	rules := livetransfer.RecordsInRules{Records: s.records}
	set, err := rules.Close(ctx, id)
	if err != nil {
		return err
	}
	if err := s.o.ApplyTransferRulesEverywhere(ctx, set); err != nil {
		return err
	}
	proved, err := rules.Proved(ctx, id)
	if err != nil {
		return err
	}
	if !proved {
		if err := s.o.IncomingDoor(ctx, priv, rec.Options.Role, true); err != nil {
			return err
		}
		wait, err := s.o.LoginsUnderWay(ctx, priv)
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if err := rules.SetProved(ctx, id); err != nil {
			return err
		}
	}
	return s.o.IncomingDoor(ctx, priv, rec.Options.Role, false)
}
