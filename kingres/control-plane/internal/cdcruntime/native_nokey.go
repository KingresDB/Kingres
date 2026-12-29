// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"slices"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
)

// keyCheckWait bounds the read of the source that creating a mirror makes; a source that does not answer in this time is left to the preflight.
const keyCheckWait = 10 * time.Second

// TablesWithoutKey returns, of the given tables ("schema.table") of a PostgreSQL source, the ones that the preflight refuses because they have no key. It is asked
// where a mirror is created or its tables are changed, so that such a table is refused at once. A source of another kind, and a source that cannot be read now, give
// an empty list: the preflight and the start make the same check and refuse before anything is made.
func (d *Driver) TablesWithoutKey(ctx context.Context, sourceID int64, tables []string) []string {
	if d.Run == nil || d.Sources == nil || len(tables) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, keyCheckWait)
	defer cancel()
	src, err := d.Run.GetSource(ctx, sourceID)
	if err != nil || src.Kind != "postgres" {
		return nil
	}
	dl, err := d.Sources.Dialer(ctx, cdcstore.Mirror{SourceID: sourceID})
	if err != nil {
		return nil
	}
	q, err := dl.Query(ctx)
	if err != nil {
		return nil
	}
	defer q.Close(context.WithoutCancel(ctx))
	if err := intransfer.ReadOnlySession(ctx, q); err != nil {
		return nil
	}
	_, facts, err := intransfer.ReadSourceFacts(ctx, q, intransfer.Selection{Tables: tables})
	if err != nil {
		return nil
	}
	var out []string
	for _, it := range cdcnative.PGPreflight(facts, cdcnative.PreflightRequest{CanEmitMessage: true}).Items {
		if it.ID == cdcnative.ItemNoKey && slices.Contains(tables, it.Subject) {
			out = append(out, it.Subject)
		}
	}
	return out
}
