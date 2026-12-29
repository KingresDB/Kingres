// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

// UpdateSystemExtensions brings the extensions of KingresDB in the system database (kingres_system) of EVERY primary of EVERY shard group to the default version of the package.
// Each group has its own copy of that database: after an image-only roll (the servers started from a newer image, no upgrade run) the databases of the users are updated by the
// request of the operator or by the upgrade, and the system databases by nothing, and kingres.promote_node then refuses the standby of a group whose copy is behind (it checks
// that the extension of the node it promotes has the version of the library). The job makes the pass on the primaries of this server and asks every other server, on every pass,
// to do the same (ApplySystemExtensions); a standby has the change by replication. A server makes the update only when every other server offers the same version: a server that
// still has the old package would get an extension that its library does not know. A server that cannot be read, or has another package, leaves the extension for the next pass.
// The servers are asked side by side, so that one that does not answer does not hold up the others.
func (o *Ops) UpdateSystemExtensions(ctx context.Context) (SystemExtensionUpdate, error) {
	res, err := o.updateSystemExtensionsLocal(ctx)
	var bad []string
	if err != nil {
		bad = append(bad, err.Error())
	}
	if o.Fanout != nil {
		servers, serr := o.Fanout.Others(ctx)
		if serr != nil {
			o.Log.Warn("reading the other servers failed", "error", serr)
			if len(res.Waiting) == 0 {
				res.Waiting = append(res.Waiting, "the other servers cannot be listed")
			}
		}
		errs := make([]error, len(servers))
		var wg sync.WaitGroup
		for i, s := range servers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = o.Fanout.Apply(ctx, s.ID, ApplySystemExtensions, struct{}{})
			}()
		}
		wg.Wait()
		for i, aerr := range errs {
			if aerr != nil {
				bad = append(bad, fmt.Sprintf("server %s: %v", servers[i].ID, aerr))
			}
		}
	}
	if len(bad) > 0 {
		return res, fmt.Errorf("updating the extensions of database %s: %s", sysdb.Database, strings.Join(bad, "; "))
	}
	return res, nil
}

// updateSystemExtensionsLocal is the update on the primaries that this server runs (ApplySystemExtensions).
func (o *Ops) updateSystemExtensionsLocal(ctx context.Context) (res SystemExtensionUpdate, _ error) {
	if o.Service == nil && o.extBackendOverride == nil {
		return res, nil
	}
	var bad []string
	err := o.onSystemPrimaries(ctx, func(ctx context.Context) error {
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
			if err := b.Install(context.WithValue(ctx, extBoundedKey{}, true), sysdb.Database, ext); err != nil {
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
		return res, fmt.Errorf("updating the extensions of database %s: %s", sysdb.Database, strings.Join(bad, "; "))
	}
	return res, nil
}

// instanceConnector is what cluster.Service has for a step that acts on each primary of this server by itself.
type instanceConnector interface {
	WritableIDs() []int
	InstanceConn(ctx context.Context, id int, db string) (*pgx.Conn, error)
}

// onSystemPrimaries calls f once for the system database of every primary that this server runs, of whatever shard group. A failure on one instance does not keep f from
// the others. An instance whose system database is a standby, and one that has none, are left alone. A connector that does not know the instances is used as
// onPrimaryInstances uses it.
func (o *Ops) onSystemPrimaries(ctx context.Context, f func(ctx context.Context) error) error {
	l, ok := o.Service.(instanceConnector)
	if e, has := o.Service.(interface{ Enabled() bool }); ok && has && !e.Enabled() {
		ok = false
	}
	if !ok {
		return o.onPrimaryInstances(ctx, sysdb.Database, f)
	}
	var bad []error
	for _, id := range l.WritableIDs() {
		err := onSystemDatabase(ctx, sysdb.Database, func(ctx context.Context) (*pgx.Conn, error) { return l.InstanceConn(ctx, id, sysdb.Database) }, f)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "3D000" {
			continue
		}
		if err != nil {
			bad = append(bad, fmt.Errorf("instance %d: %w", id, err))
		}
	}
	return errors.Join(bad...)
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

// shardLibraryServes says whether the library of kingres_shard at version library runs statements with a node whose extension is at version installed (the list of
// kingres_shard_ext_version_compatible in contrib/kingres_shard/src/placement_check.c, which a test compares with this one).
func shardLibraryServes(library, installed string) bool {
	return library == "0.16" && installed == "0.15"
}

// UpdateExtensionOnConn updates extension ext (one of KingresDB) on the connection c to the default version of the package, when it is installed there at another
// version: the same check of the schema (extguard) and the same advisory lock as the extension steps. It does nothing when the extension is absent or current, or
// when the library works with the version that is there: a failover in the middle of an upgrade must not move kingres_shard ahead of the servers that still run the
// release before, whose library refuses the newer version (the last step of the upgrade updates it everywhere). In all these cases it returns "" and "", else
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
		if cur == def || ext == ExtShard && shardLibraryServes(def, cur) {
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
