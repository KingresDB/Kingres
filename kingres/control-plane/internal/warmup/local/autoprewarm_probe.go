// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"path"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The backend types of the automatic prewarm (autoprewarm.c, "autoprewarm leader" and "autoprewarm worker"). The worker connects to a database and is
// in pg_stat_activity; the leader never connects, so the design expects it not to be there (trial T-A5 reads the fact on both majors). Only an exact
// match counts: a prefix match would take a library of another name for the load.
const (
	backendWorker = "autoprewarm worker"
	backendLeader = "autoprewarm leader"
)

var autoPrewarmSettings = []string{"pg_prewarm.autoprewarm", "pg_prewarm.autoprewarm_interval", "max_worker_processes", "shared_preload_libraries"}

// readAutoPrewarm is the part of the light probe that reads the automatic prewarm of an instance: the preload list, the two settings with their
// pending restart flag, max_worker_processes, and the backends of type "autoprewarm worker" (and "autoprewarm leader") by exact type. It reads
// only; a statement that fails leaves the field it fills at its zero value and sets AutoPrewarm anyway, so that the reading says "probed".
func (s *Server) readAutoPrewarm(ctx context.Context, c Conn, res *wire.WarmInstanceInspect) {
	ap := &wire.WarmAutoPrewarm{}
	res.AutoPrewarm = ap
	rows, err := c.Query(ctx, `SELECT name::pg_catalog.text, setting::pg_catalog.text, pending_restart FROM pg_catalog.pg_settings WHERE name = ANY ($1::pg_catalog.text[])`, autoPrewarmSettings)
	if err == nil {
		for rows.Next() {
			var n, v string
			var pending bool
			if rows.Scan(&n, &v, &pending) != nil {
				continue
			}
			switch n {
			case "shared_preload_libraries":
				ap.PreloadLibraries = splitLibraries(v)
			case "max_worker_processes":
				if x, err := strconv.Atoi(v); err == nil {
					ap.MaxWorkerProcesses = &x
				}
			case "pg_prewarm.autoprewarm":
				b := v == "on"
				ap.Enabled = &b
				ap.RestartPending = ap.RestartPending || pending
			case "pg_prewarm.autoprewarm_interval":
				if x, err := strconv.Atoi(v); err == nil {
					ap.IntervalSeconds = &x
				}
				ap.RestartPending = ap.RestartPending || pending
			}
		}
		rows.Close()
	}
	for _, l := range ap.PreloadLibraries {
		if l == "pg_prewarm" {
			ap.Loaded = true
		}
	}
	var workers, leaders int
	var db *string
	_ = c.QueryRow(ctx, `SELECT count(*) FILTER (WHERE backend_type OPERATOR(pg_catalog.=) $1::pg_catalog.text), count(*) FILTER (WHERE backend_type OPERATOR(pg_catalog.=) $2::pg_catalog.text), min(datname::pg_catalog.text) FILTER (WHERE backend_type OPERATOR(pg_catalog.=) $1::pg_catalog.text) FROM pg_catalog.pg_stat_activity`,
		backendWorker, backendLeader).Scan(&workers, &leaders, &db)
	ap.Worker, ap.Leader = workers > 0, leaders > 0
	if db != nil {
		ap.Database = *db
	}
	res.AutoprewarmRunning = ap.Worker
}

// splitLibraries reads the value of shared_preload_libraries: names separated by commas, each possibly quoted and possibly with a directory in front.
func splitLibraries(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		p = strings.Trim(strings.TrimSpace(p), `"`)
		if p == "" {
			continue
		}
		out = append(out, strings.TrimSuffix(path.Base(p), ".so"))
	}
	return out
}
