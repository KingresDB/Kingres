// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// cronDatabaseSetting is the setting that names the one database in which pg_cron works (the registry's rule of that name is a database name).
const cronDatabaseSetting = "cron.database_name"

// storedConfig returns the values that the configuration API stored for the named parameters (kingres_cp.config_value): the cluster level only, or every level
// (cluster, server group, server, database) when allLevels; of several levels the narrowest wins in the map, which is enough to know that a value exists. A parameter
// without a stored value is not in the map.
func (o *Ops) storedConfig(ctx context.Context, names []string, allLevels bool) (map[string]string, error) {
	if o.storedConfigOverride != nil {
		return o.storedConfigOverride(ctx, names, allLevels)
	}
	out := map[string]string{}
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		q := `SELECT name, value FROM kingres_cp.config_value WHERE level = 'cluster' AND name = ANY($1)`
		if allLevels {
			q = `SELECT name, value FROM kingres_cp.config_value WHERE name = ANY($1)`
		}
		rows, err := tx.Query(ctx, q, names)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n, v string
			if err := rows.Scan(&n, &v); err != nil {
				return err
			}
			out[n] = v
		}
		return rows.Err()
	})
	return out, wrap(err)
}

// cronDatabaseDropProblem is the refusal of a drop of the database of pg_cron.
func cronDatabaseDropProblem(name, why string) error {
	return problem.New(problem.Conflict, fmt.Sprintf("Database %q is the database of pg_cron: %s, and the scheduler of pg_cron would restart in a loop on every server without it. "+
		"Switch pg_cron off in it (DELETE /databases/%s/extensions/pg_cron) if it is installed, remove the setting (POST /config/changes with value null for %s), restart the servers that wait for it "+
		"(POST /config/restarts), then drop the database. To keep pg_cron, name another database that has sharding on in the setting first.", name, why, name, cronDatabaseSetting))
}

// guardCronDatabase refuses to drop the database that cron.database_name names, stored or running. pg_cron works in that database only: its launcher is a background
// worker that connects to it, and when the database is gone the postmaster restarts the worker about every second, so the log fills and a worker slot is held, until the
// setting is removed and the servers are restarted. Two things name it: the stored value (the configuration the servers will have) and the value that a server RUNS (a
// removed value is still in force until the restart). A server that cannot be read, while a reachable one has the library loaded, refuses the drop too: nothing proves
// that it does not run the value. (A superuser who drops it in SQL, on a server, is not stopped by this: the guard is a check of the control plane.)
func (o *Ops) guardCronDatabase(ctx context.Context, name string) error {
	_, entry, ok := o.registry().BundledSetting(cronDatabaseSetting)
	if !ok {
		return nil // the registry has no such setting in this build
	}
	got, err := o.storedConfig(ctx, []string{cronDatabaseSetting}, false)
	if err != nil {
		return err
	}
	if got[cronDatabaseSetting] == name {
		return cronDatabaseDropProblem(name, "the cluster setting "+cronDatabaseSetting+" names it")
	}
	e, _ := o.registry().Lookup(entry)
	g := o.gather(ctx, "postgres", nil)
	loaded, unread := false, []string{}
	for _, s := range g.states {
		if !s.Reachable {
			unread = append(unread, s.Server)
			continue
		}
		libs := true
		for _, l := range e.Preload {
			libs = libs && hasLib(s.Preload, l)
		}
		if libs {
			loaded = true
		}
		if v, ok := s.Settings[cronDatabaseSetting]; ok && v == name {
			return cronDatabaseDropProblem(name, "server "+s.Server+" runs with "+cronDatabaseSetting+" = "+name+" (a removed value stays in force until the server is restarted)")
		}
	}
	if loaded && len(unread) > 0 {
		return problem.New(problem.Conflict, fmt.Sprintf("Database %q cannot be dropped now: pg_cron is loaded and server %s cannot be read, so it is not known that no server runs %s = %s. Bring the server back, then try again.", name, strings.Join(unread, ", "), cronDatabaseSetting, name))
	}
	return nil
}

// guardRemovedLibrarySettings refuses to remove a preload library while a value is stored, at any level, for a setting of the registry entry that owns it: the
// parameters of a library that is not loaded do not exist, so every later configuration apply would report the stored values failed until each is removed. The order
// is: remove the values (a restart applies that), then remove the library.
func (o *Ops) guardRemovedLibrarySettings(ctx context.Context, removed []string) error {
	var names []string
	owner := map[string]string{}
	for _, lib := range removed {
		e, ok := o.registry().PreloadEntry(lib)
		if !ok {
			continue
		}
		for _, s := range e.Settings {
			names = append(names, s.Name)
			owner[s.Name] = lib
		}
	}
	if len(names) == 0 {
		return nil
	}
	got, err := o.storedConfig(ctx, names, true)
	if err != nil {
		return err
	}
	if len(got) == 0 {
		return nil
	}
	var have []string
	for n := range got {
		have = append(have, n)
	}
	sort.Strings(have)
	return problem.New(problem.Conflict, fmt.Sprintf("The library %s cannot be removed while values are stored for its settings (%s): its parameters do not exist without it, and every later configuration change would report them failed. "+
		"Remove the values first (POST /config/changes with value null for each, at every level that has one), then remove the library.", owner[have[0]], strings.Join(have, ", ")))
}
