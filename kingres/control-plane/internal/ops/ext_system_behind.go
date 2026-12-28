// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// remoteConnector is what cluster.Service has to open a service session on an instance of any server.
type remoteConnector interface {
	RemoteConn(ctx context.Context, host string, port int, db string) (*pgx.Conn, error)
}

// The bounds of SystemExtensionsBehind: of the whole pass, and of one primary.
const (
	systemBehindWait       = time.Minute
	systemBehindPerPrimary = 10 * time.Second
)

// SystemExtensionsBehind reads the system database of the primary of every shard group and says, by extension, where it is not at the version of the package of that
// primary's server ("group 1 (b:6433) has 0.14, the package has 0.15"). unread says that a primary could not be read, so that the absence of a finding says nothing.
// A cluster with no catalog, and a connector that cannot reach other instances, give nothing.
func (o *Ops) SystemExtensionsBehind(ctx context.Context) (behind map[string][]string, unread bool, _ error) {
	rc, ok := o.Service.(remoteConnector)
	if !ok {
		return nil, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, systemBehindWait)
	defer cancel()
	c, err := o.Service.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var catalog bool
	if err := c.QueryRow(ctx, `SELECT pg_catalog.to_regclass('kingres.node') IS NOT NULL`).Scan(&catalog); err != nil || !catalog {
		return nil, err != nil, err
	}
	type primary struct {
		group int32
		host  string
		port  int
	}
	rows, err := c.Query(ctx, `SELECT group_id, host, port FROM kingres.node WHERE is_active AND role = 'primary' ORDER BY group_id`)
	if err != nil {
		return nil, true, err
	}
	primaries, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (p primary, err error) {
		err = r.Scan(&p.group, &p.host, &p.port)
		return p, err
	})
	if err != nil {
		return nil, true, err
	}
	behind = map[string][]string{}
	var bad []error
	for _, p := range primaries {
		err := func() error {
			ctx, cancel := context.WithTimeout(ctx, systemBehindPerPrimary) // one primary that does not answer does not use up the time of the others
			defer cancel()
			pc, err := rc.RemoteConn(ctx, p.host, p.port, sysdb.Database)
			if err != nil {
				return err
			}
			defer func() { _ = pc.Close(context.WithoutCancel(ctx)) }()
			rows, err := pc.Query(ctx, `SELECT e.extname::text, e.extversion, a.default_version FROM pg_catalog.pg_extension e
				JOIN pg_catalog.pg_available_extensions a ON a.name = e.extname WHERE e.extname = ANY($1) AND a.default_version <> e.extversion`, systemExtensionOrder)
			if err != nil {
				return err
			}
			var ext, have, def string
			_, err = pgx.ForEachRow(rows, []any{&ext, &have, &def}, func() error {
				behind[ext] = append(behind[ext], fmt.Sprintf("the primary of shard group %d (%s:%d) has %s, its package has %s", p.group, p.host, p.port, have, def))
				return nil
			})
			return err
		}()
		if err != nil {
			unread = true
			bad = append(bad, fmt.Errorf("the primary of shard group %d (%s:%d): %w", p.group, p.host, p.port, err))
		}
	}
	return behind, unread, errors.Join(bad...)
}

// systemBehindFindings are the alerts of a system database that is behind its package (kind extensionDiffers, database kingres_system).
func systemBehindFindings(behind map[string][]string) []extFinding {
	exts := make([]string, 0, len(behind))
	for e := range behind {
		exts = append(exts, e)
	}
	sort.Strings(exts)
	var out []extFinding
	for _, e := range exts {
		out = append(out, extFinding{AlertExtensionDiffers, extSubject(sysdb.Database, e), fmt.Sprintf(
			"The extension %s in database %s is behind the package: %s. The job extension.update of the manager leader moves it (every 10 minutes) once every server has the same package; if it stays, read the log of the manager leader for \"updating the extensions of the system database\".",
			e, sysdb.Database, strings.Join(behind[e], "; "))})
	}
	return out
}
