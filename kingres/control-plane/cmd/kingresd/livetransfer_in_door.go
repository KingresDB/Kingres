// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// door shuts the private database of the transfer to every login and checks it (ops.IncomingCheckDoor). Every step and pass that writes there, or reads the progress
// row, calls it first; it also shuts the database of a transfer that an earlier release started. A server that could not be given the rules does not stop the
// transfer: the check is of the server that is written on, and the keeper brings the rules to the others.
func (s liveInSteps) door(ctx context.Context, id int64, priv string) error {
	set, err := livetransfer.RecordsInRules{Records: s.records}.Close(ctx, id)
	if err != nil {
		return err
	}
	aerr := s.o.ApplyTransferRulesEverywhere(ctx, set)
	if err := s.o.IncomingCheckDoor(ctx, priv); err != nil {
		if aerr != nil {
			return aerr
		}
		return err
	}
	return nil
}
