// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/retention"
)

// Expire implements engine.Engine (design 11.3, R11): the plan is computed from the records of the lineage, proved against the listing of the archive, and only then
// applied, tail first: the complete marker of a backup goes first, so that a backup that is half deleted is never taken for a usable one, then its files; the WAL goes last.
// A dry run changes nothing and reports the same plan.
func (e *Engine) Expire(ctx context.Context, lin engine.Lineage, keep engine.RetentionPlan) (engine.ExpireResult, error) {
	st, err := e.Store(lin.Repository)
	if err != nil {
		return engine.ExpireResult{}, err
	}
	l := lin.Ref()
	recs, _, err := repo.ListBackups(ctx, st, l)
	if err != nil {
		return engine.ExpireResult{}, err
	}
	now := keep.Now
	if now.IsZero() {
		now = time.Now()
	}
	plan, err := retention.Compute(retention.Input{Backups: recs, Policy: keep.Policy, Now: now, Protect: keep.Protect})
	if err != nil {
		return engine.ExpireResult{}, err
	}
	objs, err := st.List(ctx, repo.ArchivePrefix(l))
	if err != nil {
		return engine.ExpireResult{}, err
	}
	var names, doomed []string
	for _, o := range objs {
		name := o.Key[strings.LastIndex(o.Key, "/")+1:]
		names = append(names, strings.TrimSuffix(name, ".gz"))
		if plan.WALDeletable(name) {
			doomed = append(doomed, o.Key)
		}
	}
	var kept []repo.BackupRecord
	isKept := map[string]bool{}
	for _, k := range plan.Keep {
		isKept[k] = true
	}
	for _, r := range recs {
		if isKept[r.Label] {
			kept = append(kept, r)
		}
	}
	if err := plan.Verify(kept, names); err != nil {
		return engine.ExpireResult{}, fmt.Errorf("the retention plan was refused: %w", err)
	}
	res := engine.ExpireResult{Kept: plan.Keep, Expired: plan.Expire, Reasons: plan.Reasons, WALDeleted: len(doomed), DryRun: keep.DryRun}
	if keep.DryRun {
		return res, nil
	}
	for _, label := range plan.Expire {
		pre := repo.BackupPrefix(l, label)
		if err := st.Delete(ctx, pre+repo.CompleteName); err != nil {
			return res, err
		}
		if _, err := repo.DeletePrefix(ctx, st, strings.TrimSuffix(pre, "/")); err != nil {
			return res, err
		}
	}
	for _, k := range doomed {
		if err := st.Delete(ctx, k); err != nil {
			return res, err
		}
	}
	return res, nil
}
