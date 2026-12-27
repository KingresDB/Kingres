// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// promoteSteps are what the promotion of a standby does to make it the primary of its group.
type promoteSteps struct {
	takeEpoch    func(context.Context) (int64, error)
	writePrimary func(epoch int64) error
	holds        func() bool
	restoreRole  func()
	promote      func(context.Context) error
}

// promoteInOrder runs them in the one safe order (ADR 0091). A majority records the next epoch of the group with this server as its owner,
// and the role file carries it before the instance is writable: no data directory with an older epoch gets a lease from then on. The role
// file says primary before the instance is one, so that from the moment it is writable nothing treats it as a standby (it could be deleted or
// rebuilt); a crash between the two leaves a standby with that role file, which does not act as a primary (instance.ActsAsPrimary) and is
// made a standby again (lease.RevertUnpromoted) or promoted by the repeat. The lease is checked last, with nothing slow before pg_promote.
func promoteInOrder(ctx context.Context, s promoteSteps) error {
	epoch, err := s.takeEpoch(ctx)
	if err != nil {
		return err
	}
	if err := s.writePrimary(epoch); err != nil {
		return err
	}
	if !s.holds() {
		s.restoreRole()
		return &internalapi.CallError{Status: http.StatusConflict, Code: "lease_not_held", Message: "This server does not hold the lease of the shard group."}
	}
	return s.promote(ctx)
}

// learnCall answers POST /lease/learn: a change of the members gives this server the records and the new set.
func learnCall(grantor *lease.Grantor, log *slog.Logger) func(context.Context, string, []byte) (any, error) {
	return func(_ context.Context, _ string, body []byte) (any, error) {
		var req lease.LearnRequest
		if err := json.Unmarshal(body, &req); err != nil || len(req.Members) == 0 {
			return nil, &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: "The records and the members are required."}
		}
		if err := grantor.Learn(req.Records, req.Members); err != nil {
			log.Error("recording the epochs of the shard groups", "error", err)
			return nil, &internalapi.CallError{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "The epochs could not be recorded."}
		}
		return struct{}{}, nil
	}
}

// resumer is what the rollback of a switchover or failover needs of the lease manager.
type resumer interface {
	Retake(ctx context.Context, group int32, proven lease.EpochRecord, unpromoted, without []string) error
	Resume(ctx context.Context, group int32) error
}

// resumeGroup takes the epoch back first and ends the hold second: a primary that was started before would be refused and would wait out
// its quiet time. When the epoch is not taken back (it cannot be read, or another server may have promoted) the hold stays, with its
// marker, and the call is answered as to be repeated: a hold that had ended would be asked about by nobody.
func resumeGroup(ctx context.Context, m resumer, group int32, proven lease.EpochRecord, unpromoted, without []string) error {
	if err := m.Retake(ctx, group, proven, unpromoted, without); err != nil {
		return &internalapi.CallError{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "The shard group is not taken back yet; repeat the call: " + err.Error()}
	}
	return m.Resume(ctx, group)
}

// restoreClaimer is what a restore needs of the lease manager; the assertion keeps the look-up below from finding nothing after a rename.
type restoreClaimer interface {
	ClaimRestored(ctx context.Context, group int32)
}

var _ restoreClaimer = (*lease.Manager)(nil)

// restoredClaim is what a restore calls once it has made a data directory again: the lease manager claims the group for it.
func restoredClaim(leases func() any) func(context.Context, int32) {
	return func(ctx context.Context, group int32) {
		if c, ok := leases().(restoreClaimer); ok {
			c.ClaimRestored(ctx, group)
		}
	}
}
