// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
)

// xgSetting is the parameter whose value enforce needs the gate objects of kingres_shard 0.15 on every server (issue 99, ADR 0085, design section 8).
const xgSetting = "kingres_shard.serializable_across_groups"

// isXgEnforce says whether a change sets the value that starts the guarantee.
func isXgEnforce(name, value string) bool {
	return strings.EqualFold(name, xgSetting) && strings.EqualFold(strings.TrimSpace(value), "enforce")
}

// XgReadyIn asks this server which of the databases cannot take part in enforce: the database that has no kingres_shard 0.15 (kingres.xg_ready() is missing
// or false there). The names come back as "database (reason)".
func (a *Agent) XgReadyIn(ctx context.Context, databases []string) ([]string, error) {
	mk, err := a.mgr().Managed(cluster.NodeID)
	if err != nil {
		return nil, err
	}
	var bad []string
	for _, db := range databases {
		c, err := a.Svc.ServiceConnAt(ctx, cluster.NodeID, mk.Port, db)
		if err != nil {
			return nil, fmt.Errorf("pgconfig: connecting to %s: %w", db, err)
		}
		why := xgNotReadyOn(ctx, c)
		_ = c.Close(context.WithoutCancel(ctx))
		if why != "" {
			bad = append(bad, db+" ("+why+")")
		}
	}
	return bad, nil
}

// xgNotReadyOn asks one database whether it can take part in enforce: "" when kingres.xg_ready() is true, otherwise the reason.
func xgNotReadyOn(ctx context.Context, c *pgx.Conn) string {
	var ready bool
	if err := c.QueryRow(ctx, "SELECT kingres.xg_ready()").Scan(&ready); err != nil {
		return "kingres_shard 0.15 is not installed"
	}
	if !ready {
		return "the gate objects of kingres_shard 0.15 are missing"
	}
	return ""
}

// xgRefusal checks the cluster before enforce is stored: every server that serves the databases reports the gate objects ready. It returns the sentence of the
// refusal, "" when the value may be stored. databases are the databases the value reaches (a database level change: that one; otherwise every sharded database).
func (l *Leader) xgRefusal(ctx context.Context, servers []srv, databases []string) string {
	if len(databases) == 0 {
		return ""
	}
	sort.Strings(databases)
	var parts []string
	for _, s := range servers {
		var chk CheckResponse
		err := l.callServer(ctx, s.ID, CallCheck, CheckRequest{Name: xgSetting, Value: "enforce", XgDatabases: databases}, &chk)
		switch {
		case err != nil:
			parts = append(parts, "server "+s.ID+": it could not be asked ("+trunc(err.Error())+")")
		case len(chk.XgNotReady) > 0:
			parts = append(parts, "server "+s.ID+": "+strings.Join(chk.XgNotReady, ", "))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sort.Strings(parts)
	return xgSetting + " = enforce is refused until every server has the gate objects of kingres_shard 0.15 (run ALTER EXTENSION kingres_shard UPDATE in the database): " + strings.Join(parts, "; ") +
		". A server without them would run cross-group SERIALIZABLE transactions without the guarantee."
}

// xgTargetDatabases returns the databases whose readiness for enforce must be checked: the one database at
// database level, else every database with sharding on. A failure to list them is returned, so that the caller
// refuses the change instead of storing it unchecked.
func xgTargetDatabases(level, scope string, list func() (map[string]bool, error)) ([]string, error) {
	if level == LevelDatabase {
		return []string{scope}, nil
	}
	m, err := list()
	if err != nil {
		return nil, err
	}
	var out []string
	for d := range m {
		out = append(out, d)
	}
	sort.Strings(out)
	return out, nil
}
