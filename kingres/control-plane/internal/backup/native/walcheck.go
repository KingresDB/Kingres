// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// CheckFirstWAL reads the first page of the first WAL segment that the backup label needs, from the archive of the lineage lin: a restore that could not even start its
// recovery is refused before anything is stopped. It refuses only what is certain: a segment that is not in the archive, or one that another database system wrote. A
// first page that is not recognised is not judged.
func (e *Engine) CheckFirstWAL(ctx context.Context, lin engine.Lineage, label string) error {
	st, err := e.Store(lin.Repository)
	if err != nil {
		return err
	}
	rec, err := repo.ReadBackup(ctx, st, lin.Ref(), label)
	if err != nil {
		return fmt.Errorf("reading the record of the backup %s: %w", label, err)
	}
	size := rec.WALSegmentSize
	if size <= 0 {
		size = DefaultWALSegmentSize
	}
	need, err := repo.RequiredSegments(rec.WALRanges, uint64(size))
	if err != nil {
		return fmt.Errorf("the WAL ranges of the backup %s: %w", label, err)
	}
	if len(need) == 0 {
		return nil
	}
	name, err := repo.ParseWALName(need[0])
	if err != nil {
		return err
	}
	a := archive.Archive{Store: st, Lineage: lin.Ref()}
	for _, suffix := range repo.WALSuffixes {
		sid, ok, err := a.ObjectSystemIdentifier(ctx, repo.ArchiveKey(lin.Ref(), name, suffix))
		if errors.Is(err, repo.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading %s, the first WAL segment of the backup %s: %w", need[0], label, err)
		}
		if ok && sid != lin.SystemIdentifier {
			return fmt.Errorf("%w: %s, the first WAL segment of the backup %s, was written by the database system %s and not by %s: the archive of the lineage %s holds WAL of another database system", ErrFirstWAL, need[0], label, sid, lin.SystemIdentifier, lin.Ref().Dir())
		}
		return nil
	}
	return fmt.Errorf("%w: %s, the first WAL segment of the backup %s, is not in the archive of the lineage %s", ErrFirstWAL, need[0], label, lin.Ref().Dir())
}

// ErrFirstWAL says that the first WAL segment a restore needs cannot be had from the archive of its lineage.
var ErrFirstWAL = errors.New("the first WAL segment of the restore is not usable")
