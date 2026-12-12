// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// OpenArgs is what the opener of a source gets at the start of a run.
type OpenArgs struct {
	Mirror cdcstore.Mirror
	// Start is the committed position of the progress row.
	Start cce.Position
	// Reset empties the target tables of the named source tables (as the applier role); the opener of a kind with no resumable snapshot calls it before it starts.
	Reset func(ctx context.Context, tables []string) error
	// Tables are the source names of the tables to read, Copy those of them that are snapshotted by this run.
	Tables, Copy []string
}

// Opened is an open source of a run: the Source the applier reads (after the gate), and the hooks that the snapshot of the kind needs. A source that has no snapshot of its own
// makes the hooks do nothing.
type Opened struct {
	Source cce.Source
	// SetHooks gives the source the function that says a table's snapshot is complete at a position, and the one that counts the rows of a chunk.
	SetHooks func(onComplete func(table string, at cce.Position), onChunk func(table string, rows int))
	// Restart asks the source to read a table's snapshot again.
	Restart func(table string)
	Closer  func() error
}

// Close ends the source.
func (o *Opened) Close() {
	if o.Closer != nil {
		_ = o.Closer()
	}
}

func nativeOpened(s *cdcnative.Session) *Opened {
	mg := s.Merger
	return &Opened{
		Source: mg,
		SetHooks: func(onComplete func(string, cce.Position), onChunk func(string, int)) {
			mg.OnComplete = onComplete
			mg.OnChunk = func(table string, rows int, _ []string, _ bool) { onChunk(table, rows) }
		},
		Restart: mg.Restart,
		Closer:  func() error { s.Close(); return nil },
	}
}
