// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The buckets of the histogram of closed windows, in seconds (phase 23, 22). The default limit of a closure is 30 minutes (clone.maxClosedSeconds).
var closedWindowBuckets = []float64{1, 2, 5, 10, 30, 60, 300, 1800}

// CloneSnapshotMetricsData is what the metrics of phase 23 are written from.
type CloneSnapshotMetricsData struct {
	// LastClosedMs is the closed window of the last clone or snapshot of each database (in milliseconds).
	LastClosedMs map[string]int64
	// ClosedMs is every closed window recorded for a clone or a snapshot.
	ClosedMs []int64
	// SnapshotCount and SnapshotBytes are, per database, the snapshots that exist (not failed) and what they hold on the servers that took the copies.
	SnapshotCount map[string]int64
	SnapshotBytes map[string]int64
	// Closures is the number of databases closed now.
	Closures int64
}

// ReadCloneSnapshotMetrics reads the rows of the registry of snapshots, the history of clones and the closure table: three small reads.
func (o *Ops) ReadCloneSnapshotMetrics(ctx context.Context) (CloneSnapshotMetricsData, error) {
	d := CloneSnapshotMetricsData{LastClosedMs: map[string]int64{}, SnapshotCount: map[string]int64{}, SnapshotBytes: map[string]int64{}}
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT database_name, closed_ms::bigint, at FROM (
			SELECT database_name, closed_ms, coalesce(taken_at, created_at) AS at FROM kingres_cp.db_snapshot WHERE closed_ms IS NOT NULL
			UNION ALL
			SELECT source_name, closed_ms, coalesce(finished_at, created_at) FROM kingres_cp.db_clone WHERE closed_ms IS NOT NULL AND mode = 'data') h ORDER BY at, database_name`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var db string
			var ms int64
			var at time.Time
			if err := rows.Scan(&db, &ms, &at); err != nil {
				rows.Close()
				return err
			}
			d.ClosedMs = append(d.ClosedMs, ms)
			d.LastClosedMs[db] = ms
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		srows, err := tx.Query(ctx, `SELECT database_name, sizes FROM kingres_cp.db_snapshot WHERE state <> 'failed'`)
		if err != nil {
			return err
		}
		for srows.Next() {
			var db string
			var raw []byte
			if err := srows.Scan(&db, &raw); err != nil {
				srows.Close()
				return err
			}
			d.SnapshotCount[db]++
			for _, b := range sizesOf(raw) {
				d.SnapshotBytes[db] += b.Bytes
			}
		}
		srows.Close()
		if err := srows.Err(); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.db_closure`).Scan(&d.Closures)
	})
	return d, err
}

// WriteCloneSnapshotMetrics writes the metrics of phase 23 in the Prometheus text format. A read that fails writes nothing (the other metrics are not held up).
func (o *Ops) WriteCloneSnapshotMetrics(w io.Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d, err := o.ReadCloneSnapshotMetrics(ctx)
	if err != nil {
		return
	}
	WriteCloneSnapshotMetricsData(w, d)
}

// WriteCloneSnapshotMetricsData is the text of the metrics from what was read.
func WriteCloneSnapshotMetricsData(w io.Writer, d CloneSnapshotMetricsData) {
	label := func(db string) string {
		return strings.NewReplacer(`\`, `\`, `"`, `\"`, "\n", `\n`).Replace(db)
	}
	sortedKeys := func(m map[string]int64) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	fmt.Fprint(w, "# HELP kingres_database_last_closed_milliseconds The window in which the last clone or snapshot of a database kept it closed.\n# TYPE kingres_database_last_closed_milliseconds gauge\n")
	for _, db := range sortedKeys(d.LastClosedMs) {
		fmt.Fprintf(w, "kingres_database_last_closed_milliseconds{database=\"%s\"} %d\n", label(db), d.LastClosedMs[db])
	}
	fmt.Fprint(w, "# HELP kingres_database_closed_window_seconds The windows in which clones and snapshots kept a database closed.\n# TYPE kingres_database_closed_window_seconds histogram\n")
	var sum float64
	for _, ms := range d.ClosedMs {
		sum += float64(ms) / 1000
	}
	for _, b := range closedWindowBuckets {
		n := 0
		for _, ms := range d.ClosedMs {
			if float64(ms)/1000 <= b {
				n++
			}
		}
		fmt.Fprintf(w, "kingres_database_closed_window_seconds_bucket{le=\"%g\"} %d\n", b, n)
	}
	fmt.Fprintf(w, "kingres_database_closed_window_seconds_bucket{le=\"+Inf\"} %d\nkingres_database_closed_window_seconds_sum %g\nkingres_database_closed_window_seconds_count %d\n", len(d.ClosedMs), sum, len(d.ClosedMs))
	fmt.Fprint(w, "# HELP kingres_database_snapshots The snapshots of a database that exist.\n# TYPE kingres_database_snapshots gauge\n")
	for _, db := range sortedKeys(d.SnapshotCount) {
		fmt.Fprintf(w, "kingres_database_snapshots{database=\"%s\"} %d\n", label(db), d.SnapshotCount[db])
	}
	fmt.Fprint(w, "# HELP kingres_database_snapshot_bytes What the snapshots of a database hold on the servers that took the copies.\n# TYPE kingres_database_snapshot_bytes gauge\n")
	for _, db := range sortedKeys(d.SnapshotBytes) {
		fmt.Fprintf(w, "kingres_database_snapshot_bytes{database=\"%s\"} %d\n", label(db), d.SnapshotBytes[db])
	}
	fmt.Fprintf(w, "# HELP kingres_database_closures The databases that a clone, a snapshot or a going back keeps closed now.\n# TYPE kingres_database_closures gauge\nkingres_database_closures %d\n", d.Closures)
}
