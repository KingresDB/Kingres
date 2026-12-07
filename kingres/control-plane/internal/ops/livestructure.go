// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/dumpnorm"
)

// LiveStructure gives the normalised pre-data and post-data of a database (the tables first; the primary keys, the unique constraints, the indexes and the replica identity after), the logical schema without the bucket level, for the structure of a live transfer (phase 24, design
// section 27.12, W4). It is the first part of an export: the schema is read and dumped by the service role in one read-only transaction, then run through the
// normaliser of the archive. Nothing is written anywhere.
func (o *Ops) LiveStructure(ctx context.Context, database string) (pre, post string, err error) {
	w, err := o.takeStructure(ctx, dbExportParams{Database: database})
	if err != nil {
		return "", "", err
	}
	norm, err := dumpnorm.Normalise(w.rawPre, w.rawPost, w.facts.normFacts())
	if err != nil {
		return "", "", err
	}
	return norm.Pre, norm.Post, nil
}

// LiveRebalanceRunning says whether a rebalance task is pending or running: a push does not start while the placement of the buckets moves (preflight item
// rebalance_running).
func (o *Ops) LiveRebalanceRunning(ctx context.Context) (bool, error) {
	return o.rebalanceActive(ctx), nil
}
