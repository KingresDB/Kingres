// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// systemExtensionOrder are the extensions of KingresDB that the system database can have, in the order of the upgrade. kingres_ledger is not among them: it is updated by the
// ledger client, and the system database has no ledger.
var systemExtensionOrder = []string{ExtShard, ExtColumnar, ExtTimepart, ExtSketch}

// SystemExtensionUpdate is the result of one pass of UpdateSystemExtensions.
type SystemExtensionUpdate struct {
	// Updated names the extensions that were moved to the version of the package ("kingres_shard 0.12 -> 0.13").
	Updated []string
	// Waiting names the extensions that were left for a later pass, and why.
	Waiting []string
}

// UpdateSystemExtensions brings the extensions of KingresDB in the system database (kingres_system) to the default version of the package of this server. After an
// image-only roll (the servers started from a newer image, no upgrade run) the databases of the users are updated by the request of the operator or by the upgrade, and
// the system database by nothing: it kept kingres_shard at the old version, and kingres.promote_node then refused the standby of the map group (it checks that the
// extension of the node it promotes has the version of the library). It is made on the system database of this server when that is the primary (a standby has the
// change by replication), under the advisory lock of the extension steps, and only when every other server offers the same version: a server that still has the old
// package would get an extension that its library does not know. A server that cannot be read, or has another package, leaves the extension for the next pass.
//
// The job runs on the manager leader, which need not sit on the server that holds the primary of the map group. When the system database of this server is a standby (or
// there is none), the other servers are asked (ApplySystemExtensions): the one that holds the primary does the update, the others find a standby and do nothing.
func (o *Ops) UpdateSystemExtensions(ctx context.Context) (SystemExtensionUpdate, error) {
	res, ran, err := o.updateSystemExtensionsLocal(ctx)
	if ran || o.Fanout == nil {
		return res, err
	}
	var bad []string
	if err != nil {
		bad = append(bad, err.Error())
	}
	servers, serr := o.Fanout.Others(ctx)
	if serr != nil {
		bad = append(bad, fmt.Sprintf("the other servers cannot be listed: %v", serr))
	}
	for _, s := range servers {
		if aerr := o.Fanout.Apply(ctx, s.ID, ApplySystemExtensions, struct{}{}); aerr != nil {
			bad = append(bad, fmt.Sprintf("server %s: %v", s.ID, aerr))
		}
	}
	if len(bad) > 0 {
		return res, fmt.Errorf("updating the extensions of database %s: %s", sysdb.Database, strings.Join(bad, "; "))
	}
	return res, nil
}

// updateSystemExtensionsLocal is the update on this server (ApplySystemExtensions): ran says that the system database of this server is a primary, so that the pass was made
// (or had nothing to do) here and no other server has to be asked.
func (o *Ops) updateSystemExtensionsLocal(ctx context.Context) (res SystemExtensionUpdate, ran bool, _ error) {
	if o.Service == nil && o.extBackendOverride == nil {
		return res, true, nil
	}
	var bad []string
	err := o.onPrimaryInstances(ctx, sysdb.Database, func(ctx context.Context) error {
		ran = true
		b := o.ext()
		for _, ext := range systemExtensionOrder {
			cur, err := b.Installed(ctx, sysdb.Database, ext)
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v", ext, err))
				continue
			}
			if cur == "" {
				continue
			}
			def, err := b.Available(ctx, sysdb.Database, ext)
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v", ext, err))
				continue
			}
			if def == "" || def == cur {
				continue
			}
			if why := o.othersLackVersion(ctx, ext, def); why != "" {
				res.Waiting = append(res.Waiting, fmt.Sprintf("%s %s -> %s: %s", ext, cur, def, why))
				continue
			}
			if err := b.Install(ctx, sysdb.Database, ext); err != nil {
				bad = append(bad, fmt.Sprintf("%s %s -> %s: %v", ext, cur, def, err))
				continue
			}
			res.Updated = append(res.Updated, fmt.Sprintf("%s %s -> %s", ext, cur, def))
		}
		return nil
	})
	if err != nil {
		bad = append(bad, err.Error())
	}
	if len(bad) > 0 {
		return res, ran, fmt.Errorf("updating the extensions of database %s: %s", sysdb.Database, strings.Join(bad, "; "))
	}
	return res, ran, nil
}

// othersLackVersion returns why the other servers do not all offer version def of extension ext ("" when they do, or when there are no other servers). A list of the
// servers that cannot be read is not "no other servers": the update waits for the next pass.
func (o *Ops) othersLackVersion(ctx context.Context, ext, def string) string {
	var servers []OtherServer
	if o.Fanout != nil {
		var err error
		if servers, err = o.Fanout.Others(ctx); err != nil {
			o.Log.Warn("reading the other servers failed", "error", err)
			return "the other servers cannot be listed"
		}
	}
	for _, s := range servers {
		// The package of a server is the same for every database: "postgres" is the database that every server has.
		st, err := o.extReaderOrDefault().ServerState(ctx, s.ID, "postgres", nil)
		if err != nil || !st.Reachable {
			return fmt.Sprintf("server %s cannot be read", s.ID)
		}
		if st.Available[ext] != def {
			return fmt.Sprintf("server %s has version %q of the package", s.ID, st.Available[ext])
		}
	}
	return ""
}

// UpdateExtensionOnConn updates extension ext (one of KingresDB) on the connection c to the default version of the package, when it is installed there at another
// version: the same check of the schema (extguard) and the same advisory lock as the extension steps. It does nothing when the extension is absent or current, and
// it returns the version it had and the one it has. The failover of the map group uses it on the promoted instance, which is writable, before kingres.promote_node
// compares the version of the extension of that node with the library. It waits at most 10 s for a lock and 60 s for a statement (SET LOCAL), so that it cannot hold the failover.
func UpdateExtensionOnConn(ctx context.Context, c *pgx.Conn, ext string) (from, to string, err error) {
	if !projectExtensions[ext] || ext == ExtLedger {
		return "", "", errors.New("this extension cannot be handled")
	}
	err = inExtTxBounded(ctx, c, ext, true, func(tx pgx.Tx) error {
		var cur, def string
		if err := tx.QueryRow(ctx, "SELECT extversion FROM pg_catalog.pg_extension WHERE extname = $1", ext).Scan(&cur); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT default_version FROM pg_catalog.pg_available_extensions WHERE name = $1", ext).Scan(&def); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if cur == def {
			return nil
		}
		if err := (pgExt{}).installIn(ctx, tx, ext); err != nil {
			return err
		}
		from, to = cur, def
		return nil
	})
	return from, to, err
}
