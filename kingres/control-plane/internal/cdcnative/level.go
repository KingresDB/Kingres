// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"bytes"
	"context"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// SendLevel writes the marker of a cutover's level (design section 6, "Level"): after the administrator said the writers are stopped, the marker goes into the source's
// log, and the level is reached when the committed position of the mirror passes it, because every transaction that committed before the marker is delivered before it
// and applied before the position moves past it. The marker is P of the proof (cdccutover.Proof); it is never compared with a later head of an idle source.
func SendLevel(ctx context.Context, e Emitter, mirror int64, nonce string) (uint64, error) {
	return e.Emit(ctx, Mark{Kind: MarkLevel, Mirror: mirror, Nonce: nonce})
}

// LevelTracker remembers the markers the stream delivered (Merger.OnLevel) and answers whether the committed position passed one.
type LevelTracker struct {
	mu   sync.Mutex
	seen map[string]cce.Position
}

// Seen is the callback for Merger.OnLevel.
func (t *LevelTracker) Seen(m Mark, p cce.Position) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = map[string]cce.Position{}
	}
	t.seen[m.Nonce] = p
}

// Reached says whether the marker of the nonce was delivered and the committed position (the progress row) is at or past it. For the Proof, this is LevelReached.
func (t *LevelTracker) Reached(nonce string, committed cce.Position) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	p, ok := t.seen[nonce]
	return ok && committed.Kind == p.Kind && bytes.Compare(committed.Order, p.Order) >= 0
}
