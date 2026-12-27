// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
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
// Once per transfer, after the rules are proved, the step waits as long as a login may take (the longest authentication_timeout of any instance): a session that a
// server began under the old rules is in by then, or gone, and is ended. The wait is not part of the time that the failures are tried again for. The log and, during
// the prepare, the detail of the transfer say that it waits; a cancel of the task ends it.
func (s liveInSteps) door(ctx context.Context, id int64, priv string) error {
	end := time.Now().Add(doorRetryFor)
	for {
		waited, err := s.shutOnce(ctx, id, priv)
		end = end.Add(waited)
		var refused *transfer.Error
		if err == nil || (errors.As(err, &refused) && !refused.Retryable) || time.Now().After(end) {
			return err
		}
		if s.log != nil {
			s.log.Warn("the private database of an incoming transfer is not proved shut yet; the step tries again", "transfer", id, "error", err)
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

// shutOnce is one try of door; it answers how long it waited for logins.
func (s liveInSteps) shutOnce(ctx context.Context, id int64, priv string) (time.Duration, error) {
	rec, _, err := s.load(ctx, id)
	if err != nil {
		return 0, err
	}
	rules := livetransfer.RecordsInRules{Records: s.records}
	set, err := rules.Close(ctx, id)
	if err != nil {
		return 0, err
	}
	if err := s.o.ApplyTransferRulesEverywhere(ctx, set); err != nil {
		return 0, err
	}
	proved, err := rules.Proved(ctx, id)
	if err != nil {
		return 0, err
	}
	var waited time.Duration
	if !proved {
		if err := s.o.IncomingDoor(ctx, priv, rec.Options.Role, true); err != nil {
			return 0, err
		}
		wait, err := s.o.LoginsUnderWay(ctx)
		if err != nil {
			return 0, err
		}
		if err := s.awaitLogins(ctx, rec, wait); err != nil {
			return 0, err
		}
		waited = wait
		if err := rules.SetProved(ctx, id); err != nil {
			return waited, err
		}
	}
	return waited, s.o.IncomingDoor(ctx, priv, rec.Options.Role, false)
}

// detailAwaitingLogins is the detail of a preparing transfer while it waits for the logins under way.
const detailAwaitingLogins = "waiting_for_logins"

func (s liveInSteps) awaitLogins(ctx context.Context, rec liveInRecord, wait time.Duration) error {
	if s.log != nil {
		s.log.Info("waiting for logins under way before the private database of an incoming transfer counts as shut", "transfer", rec.ID, "seconds", int(wait/time.Second))
	}
	if rec.State == livetransfer.StatePreparing {
		detail := fmt.Sprintf("%s: %d s", detailAwaitingLogins, int(wait/time.Second))
		if err := s.rec.SetDetail(ctx, rec.ID, detail); err != nil {
			return err
		}
		defer func() { _ = s.rec.SetDetail(context.WithoutCancel(ctx), rec.ID, "") }()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}
