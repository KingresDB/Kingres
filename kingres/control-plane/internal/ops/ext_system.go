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
// to do the same (ApplySystemExtensions); a standby has the change by replication. The update is made only when every server offers the same version: a server that still has the
// old package would get an extension that its library does not know, and its group could not fail over. Only the manager leader has the list of the servers, so it decides and
// sends the versions with the request (systemExtOp); the server that is asked never decides by itself. A server that cannot be read, or has another package, leaves the whole
// pass for the next one.
// The servers are asked side by side, so that one that does not answer does not hold up the others.
func (o *Ops) UpdateSystemExtensions(ctx context.Context) (SystemExtensionUpdate, error) {
	agreed, servers, why := o.agreedSystemExtensions(ctx)
	res, err := o.updateSystemExtensionsLocal(ctx, agreed, why)
	var bad []string
	if err != nil {
		bad = append(bad, err.Error())
	}
	if why == "" && len(servers) > 0 {
		errs := make([]error, len(servers))
		var wg sync.WaitGroup
		for i, s := range servers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = o.Fanout.Apply(ctx, s.ID, ApplySystemExtensions, systemExtOp{Versions: agreed})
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

// systemExtOp is the request ApplySystemExtensions: the versions that the package of every server has, by extension. A request without them (a manager leader of 0.6.0 or
// older sends none, also while it runs the old package itself) updates nothing.
type systemExtOp struct {
	Versions map[string]string `json:"versions,omitempty"`
}

// agreedSystemExtensions reads the package of this server and of every other one: the default versions of the extensions of the system database when they are the same
// everywhere, or why they are not known to be (then nothing is updated). A list of the servers that cannot be read is not "no other servers".
func (o *Ops) agreedSystemExtensions(ctx context.Context) (agreed map[string]string, servers []OtherServer, why string) {
	if o.Service == nil && o.extBackendOverride == nil {
		return nil, nil, ""
	}
	if o.Fanout != nil {
		var err error
		if servers, err = o.Fanout.Others(ctx); err != nil {
			o.Log.Warn("reading the other servers failed", "error", err)
			return nil, nil, "the other servers cannot be listed"
		}
	}
	agreed = map[string]string{}
	for _, ext := range systemExtensionOrder {
		def, err := o.ext().Available(ctx, sysdb.Database, ext)
		if err != nil {
			o.Log.Warn("reading the package of this server failed", "extension", ext, "error", err)
			return nil, servers, "the package of this server cannot be read"
		}
		if def != "" {
			agreed[ext] = def
		}
	}
	for _, s := range servers {
		// The package of a server is the same for every database: "postgres" is the database that every server has.
		st, err := o.extReaderOrDefault().ServerState(ctx, s.ID, "postgres", nil)
		if err != nil || !st.Reachable {
			return nil, servers, fmt.Sprintf("server %s cannot be read", s.ID)
		}
		for _, ext := range systemExtensionOrder {
			if st.Available[ext] != agreed[ext] {
				return nil, servers, fmt.Sprintf("server %s has version %q of the package of %s and this server %q", s.ID, st.Available[ext], ext, agreed[ext])
			}
		}
	}
	return agreed, servers, ""
}

// updateSystemExtensionsLocal is the update on the primaries that this server runs (ApplySystemExtensions), to the versions agreed. An extension that is behind and not in
// agreed waits; why says the reason when it is known.
func (o *Ops) updateSystemExtensionsLocal(ctx context.Context, agreed map[string]string, why string) (res SystemExtensionUpdate, _ error) {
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
			if agreed[ext] != def {
				reason := why
				if reason == "" {
					reason = "the manager leader has not found this version on every server"
				}
				res.Waiting = append(res.Waiting, fmt.Sprintf("%s %s -> %s: %s", ext, cur, def, reason))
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
