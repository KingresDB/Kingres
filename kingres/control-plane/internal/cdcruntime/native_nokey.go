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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// keyCheckWait bounds the read of the source that creating a mirror makes; a source that does not answer in this time is left to the preflight.
const keyCheckWait = 10 * time.Second

// KeyRefusals returns, of the given tables ("schema.table", with their insertOnly) of a PostgreSQL source, the ones that the preflight refuses for their key. It is
// asked where a mirror is created or its tables are changed, so that such a table is refused at once. A source of another kind, and a source that cannot be read now,
// give an empty list: the preflight and the start make the same check and refuse before anything is made.
func (d *Driver) KeyRefusals(ctx context.Context, sourceID int64, insertOnly map[string]bool) []cdcnative.TableRefusal {
	if d.Run == nil || d.Sources == nil || len(insertOnly) == 0 {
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
	var tables []string
	for t := range insertOnly {
		tables = append(tables, t)
	}
	slices.Sort(tables)
	_, facts, err := intransfer.ReadSourceFacts(ctx, q, intransfer.Selection{Tables: tables})
	if err != nil {
		return nil
	}
	return cdcnative.KeyRefusals(facts, insertOnly)
}

// refuseDeferrableKeys refuses, before a publication is made, a table that the publication would break for the source's application.
func refuseDeferrableKeys(ctx context.Context, q intransfer.Querier, tables [][2]string) error {
	var names []string
	for _, t := range tables {
		names = append(names, t[0]+"."+t[1])
	}
	_, facts, err := intransfer.ReadSourceFacts(ctx, q, intransfer.Selection{Tables: names})
	if err != nil {
		return err
	}
	for _, n := range names {
		if t, ok := facts.Table(n); ok && t.DeferrableKey {
			return problem.New(problem.Conflict, cdcnative.DeferrableKeyText(n))
		}
	}
	return nil
}
