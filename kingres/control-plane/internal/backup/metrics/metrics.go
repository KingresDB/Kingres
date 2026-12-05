// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package metrics writes the Prometheus text of backup and restore (design 23). The series exist only while the feature is on: while it is off nothing is written, so a
// scrape of a cluster that never switched it on has no line of the feature. A series that has no value yet (the last verified backup of a group that was never verified)
// is absent and not zero, so that an alert on its age cannot fire on a missing value by accident.
package metrics

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

// Write writes the series of the catalogue and of this server. scratchDir is the scratch place of the restores of this server and server the name it is labelled with.
// The two series of the archive (kingres_backup_archive_behind_segments and kingres_backup_archive_last_success_timestamp_seconds) are made from what the monitors of the
// servers reported to the leader (catalog.LoadReadings): a group has the largest backlog of its instances and the newest success, and a reading that is stale is not used.
func Write(ctx context.Context, w io.Writer, db catalog.DB, scratchDir, server string, now time.Time) error {
	on, err := catalog.Enabled(ctx, db)
	if err != nil {
		return err
	}
	if !on {
		return nil
	}
	if err := perGroup(ctx, w, db, "kingres_backup_last_complete_timestamp_seconds", "The time the newest complete backup of a group was recorded.",
		`SELECT l.group_id, extract(epoch FROM max(b.created_at)) FROM kingres_cp.backup_backup b JOIN kingres_cp.backup_lineage l ON l.id = b.lineage_id
		 WHERE b.state IN ('complete', 'verifying', 'verified', 'verify_failed') GROUP BY l.group_id`); err != nil {
		return err
	}
	if err := perGroup(ctx, w, db, "kingres_backup_last_verified_timestamp_seconds", "The time the newest verified backup of a group was verified; absent until a verification has run.",
		`SELECT l.group_id, extract(epoch FROM max(b.verified_at)) FROM kingres_cp.backup_backup b JOIN kingres_cp.backup_lineage l ON l.id = b.lineage_id
		 WHERE b.state = 'verified' AND b.verified_at IS NOT NULL GROUP BY l.group_id`); err != nil {
		return err
	}
	rows, err := db.Query(ctx, `SELECT r.name, b.kind, sum(b.stored_bytes)::float8 FROM kingres_cp.backup_backup b JOIN kingres_cp.backup_lineage l ON l.id = b.lineage_id
		JOIN kingres_cp.backup_repository r ON r.id = l.repository_id WHERE b.state NOT IN ('failed', 'expired') GROUP BY r.name, b.kind ORDER BY r.name, b.kind`)
	if err != nil {
		return err
	}
	var lines []string
	for rows.Next() {
		var repo, kind string
		var v float64
		if err := rows.Scan(&repo, &kind, &v); err != nil {
			rows.Close()
			return err
		}
		lines = append(lines, fmt.Sprintf("kingres_backup_bytes{repository=%q,kind=%q} %g\n", repo, kind, v))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	head(w, "kingres_backup_bytes", "gauge", "The stored size of the backups of a repository, by kind.")
	for _, l := range lines {
		_, _ = io.WriteString(w, l)
	}
	var failed int64
	if err := db.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_run WHERE state IN ('failed', 'partial')`).Scan(&failed); err != nil {
		return err
	}
	head(w, "kingres_backup_runs_failed_total", "counter", "Backup runs that ended failed or partial.")
	fmt.Fprintf(w, "kingres_backup_runs_failed_total %d\n", failed)
	var age *float64
	if err := db.QueryRow(ctx, `SELECT extract(epoch FROM $1::timestamptz - max(taken_at))::float8 FROM kingres_cp.backup_restore_point WHERE state = 'taken'`, now).Scan(&age); err != nil {
		return err
	}
	if age != nil {
		head(w, "kingres_backup_restore_point_age_seconds", "gauge", "The age of the newest restore point that was taken.")
		fmt.Fprintf(w, "kingres_backup_restore_point_age_seconds %g\n", *age)
	}
	if err := archiveSeries(ctx, w, db, now); err != nil {
		return err
	}
	head(w, "kingres_backup_scratch_bytes", "gauge", "The size of the scratch place of the restores and verifications of this server.")
	fmt.Fprintf(w, "kingres_backup_scratch_bytes{server=%q} %d\n", server, dirSize(scratchDir))
	return nil
}

func head(w io.Writer, name, typ, help string) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
}

// perGroup writes one gauge with a series for each group that the query returns.
func perGroup(ctx context.Context, w io.Writer, db catalog.DB, name, help, sql string) error {
	rows, err := db.Query(ctx, sql)
	if err != nil {
		return err
	}
	defer rows.Close()
	vals := map[int]float64{}
	for rows.Next() {
		var g int
		var v float64
		if err := rows.Scan(&g, &v); err != nil {
			return err
		}
		vals[g] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(vals) == 0 {
		return nil
	}
	head(w, name, "gauge", help)
	var groups []int
	for g := range vals {
		groups = append(groups, g)
	}
	sort.Ints(groups)
	for _, g := range groups {
		fmt.Fprintf(w, "%s{group=\"%d\"} %.0f\n", name, g, vals[g])
	}
	return nil
}

// dirSize adds up the files below dir; a place that is not there is empty.
func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}
