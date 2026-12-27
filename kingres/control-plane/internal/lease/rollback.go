// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// A rollback of the whole cluster to a version without epochs (ADR 0091). Such a version rewrites the grants file without the epochs, and
// may fail groups over without anybody counting. After the next upgrade the epochs from before say nothing: the directory that was left
// behind has the higher one. A server finds this by its grants file, which a version with epochs always marks.

// epochFormat is what a server with epochs writes into its grants file.
const epochFormat = 2

// RolledBack says whether the grants file of the lease directory was rewritten by a version without epochs since this server recorded them
// (marker is the file that says it did), and whom that file names as the holder of each group.
func RolledBack(dir, marker string) (holders map[int32]string, rolled bool, err error) {
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("lease: reading %s: %w", marker, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, GrantsFile)) //nolint:gosec // a fixed name in the lease directory
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("lease: reading the grants: %w", err)
	}
	var p persisted
	if err := json.Unmarshal(b, &p); err != nil || p.EpochFormat != 0 {
		return nil, false, nil // an unreadable file is refused by NewGrantor
	}
	holders = map[int32]string{}
	for _, g := range p.Grants {
		holders[g.Group] = g.Holder
	}
	return holders, true, nil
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
