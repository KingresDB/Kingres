// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package metrics

import (
	"context"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

// archiveSeries writes the two series of the archive from the readings that the monitors of the servers sent to the leader (catalog.LoadReadings): a gauge of how many
// segments wait to be archived and the time the archiver last archived one. A group has the largest backlog of its instances (the one that is furthest behind is the one
// that fills a disk) and the newest success (an instance that archives keeps the chain going). A reading that is stale (a server that stopped reporting) is not used, so
// that a silent server shows as an absent series and not as a number that has not changed; a group whose archiver never succeeded has a backlog series and no time series.
func archiveSeries(ctx context.Context, w io.Writer, db catalog.DB, now time.Time) error {
	readings, err := catalog.LoadReadings(ctx, db)
	if err != nil {
		return err
	}
	behind := map[int32]int{}
	last := map[int32]int64{}
	for _, it := range catalog.CurrentItems(readings, now) {
		if it.BehindSegments > behind[it.Group] {
			behind[it.Group] = it.BehindSegments
		} else if _, ok := behind[it.Group]; !ok {
			behind[it.Group] = it.BehindSegments
		}
		if it.LastSuccessUnix > last[it.Group] {
			last[it.Group] = it.LastSuccessUnix
		}
	}
	if len(behind) == 0 {
		return nil
	}
	groups := make([]int, 0, len(behind))
	for g := range behind {
		groups = append(groups, int(g))
	}
	sort.Ints(groups)
	head(w, "kingres_backup_archive_behind_segments", "gauge", "The WAL segments of a group that wait to be archived (the largest of its instances).")
	for _, g := range groups {
		fmt.Fprintf(w, "kingres_backup_archive_behind_segments{group=\"%d\"} %d\n", g, behind[int32(g)]) //nolint:gosec // a group id is small
	}
	wrote := false
	for _, g := range groups {
		if t := last[int32(g)]; t > 0 { //nolint:gosec // a group id is small
			if !wrote {
				head(w, "kingres_backup_archive_last_success_timestamp_seconds", "gauge", "The time the archiver of a group last archived a segment; absent until one did.")
				wrote = true
			}
			fmt.Fprintf(w, "kingres_backup_archive_last_success_timestamp_seconds{group=\"%d\"} %d\n", g, t)
		}
	}
	return nil
}
