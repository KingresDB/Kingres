// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"fmt"
	"os"
)

// A rollback of the whole cluster to a version without epochs (ADR 0091). Such a version rewrites the grants file without the epochs, and
// may fail groups over without anybody counting. After the next upgrade the epochs from before say nothing: the directory that was left
// behind has the higher one. A server finds this by its grants file, which a version with epochs always marks.

// epochFormat is what a server with epochs writes into its grants file.
const epochFormat = 2

// epochsAreVoidHere says whether a majority of the members answers that its epochs are void and that this server held the lease of the
// group last. Only then does the epoch of the directory here not count: what the files of this server alone say is no proof, because a
// server that was down during a failover of the time without epochs still names itself.
func (m *Manager) epochsAreVoidHere(ctx context.Context, group int32) bool {
	members := m.memberList()
	n := 0
	for _, a := range m.ask(ctx, members, Request{Group: group, DurationMs: m.c.Duration.Milliseconds(), DryRun: true, NoData: true}) {
		if a.err == nil && a.r.RolledBack && a.r.Owner == m.c.Self {
			n++
		}
	}
	return len(members) > 0 && n >= majority(members)
}

// voidOlderEpochs drops the records of a grantor whose file was rewritten by a version without epochs.
func (g *Grantor) voidOlderEpochs() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, err := os.Stat(g.path); err != nil || g.format != 0 {
		return nil
	}
	g.rolledBack, g.blank, g.epochs, g.format = true, false, map[int32]EpochRecord{}, epochFormat
	for group, held := range g.grants {
		g.epochs[group] = EpochRecord{Owner: held.holder}
	}
	if err := g.persistLocked(); err != nil {
		return fmt.Errorf("lease: recording that the epochs from before are void: %w", err)
	}
	return nil
}
