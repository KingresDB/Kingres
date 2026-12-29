// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The extensions of a release in the order of the guide (design section 9, step 8): the shard extension first, the columnar one before the time partitions, the sketch one, and the
// ledger one, which is updated here and nowhere else. A database that does not have an extension is not asked for it.
const ExtShard, ExtLedger = "kingres_shard", "kingres_ledger"

var UpgradeExtensionOrder = []string{ExtShard, ExtColumnar, ExtTimepart, ExtSketch, ExtLedger}

var projectExtensions = map[string]bool{ExtShard: true, ExtColumnar: true, ExtTimepart: true, ExtSketch: true, ExtLedger: true}

// extUpgradeLocal is ApplyExtensionUpgrade on this server: the update of an extension of the project in a database that has it, each through its own path. The ledger goes through
// the operation of the ledger client that the task ledger.upgrade uses (it compares the installed version with the one of the library and runs ALTER EXTENSION kingres_ledger
// UPDATE); the others go through the update path of the extension steps (the trust check of the schema, ALTER EXTENSION ... UPDATE to the default version of this server's package,
// nothing when it is there already).
func (o *Ops) extUpgradeLocal(ctx context.Context, p extensionOp) error {
	if !projectExtensions[p.Extension] {
		return errors.New("this extension cannot be handled")
	}
	have, err := o.ext().Installed(ctx, p.Database, p.Extension)
	if err != nil {
		return err
	}
	if have == "" {
		return nil // nothing to update here
	}
	if p.Extension == ExtLedger {
		if o.ledgerUpgradeOverride != nil {
			return o.ledgerUpgradeOverride(ctx, p.Database)
		}
		return o.clientLocal(ctx, ledgerClientOp{Op: "upgrade", Database: p.Database})
	}
	// on every primary this server runs, as the install does (extInstallLocal)
	return o.onPrimaryInstancesSkipping(ctx, p.Database, true, func(ctx context.Context) error {
		if have, err := o.ext().Installed(ctx, p.Database, p.Extension); err != nil || have == "" {
			return err // a primary of another group that has no copy of the extension has nothing to update
		}
		return o.ext().Install(ctx, p.Database, p.Extension)
	})
}

// upgradeExtensionEverywhere updates one extension of one database on this server and on every other, and returns the failures, one for each server.
func (o *Ops) upgradeExtensionEverywhere(ctx context.Context, db, ext string) []string {
	var bad []string
	op := extensionOp{Database: db, Extension: ext}
	if err := o.extUpgradeLocal(ctx, op); err != nil {
		bad = append(bad, fmt.Sprintf("%s: %v", o.ServerHost, err))
	}
	if o.Fanout != nil {
		// not o.others(): a list that cannot be read must not leave the other servers out without a word
		servers, err := o.Fanout.Others(ctx)
		if err != nil {
			bad = append(bad, fmt.Sprintf("the other servers cannot be listed: %v", err))
		}
		for _, s := range servers {
			if err := o.Fanout.Apply(ctx, s.ID, ApplyExtensionUpgrade, op); err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v", s.ID, err))
			}
		}
	}
	return bad
}

// UpgradeExtensions updates each extension of order in each database of dbs that has it, on this server and on every other: the step of the upgrade that follows the point of no
// return. It does not stop at the first failure: every database and extension is tried, and the error names every one that failed. It is idempotent.
func (o *Ops) UpgradeExtensions(ctx context.Context, dbs, order []string) error {
	var bad []string
	for _, ext := range order {
		for _, db := range dbs {
			v, err := o.ext().Installed(ctx, db, ext)
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s in %s: %v", ext, db, err))
				continue
			}
			if v == "" {
				continue
			}
			for _, b := range o.upgradeExtensionEverywhere(ctx, db, ext) {
				bad = append(bad, fmt.Sprintf("updating %s in database %s: %s", ext, db, b))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s", strings.Join(bad, "; "))
	}
	return nil
}

// UpgradeDatabases lists the databases of this cluster that the extensions are updated in: every database that accepts connections and is not a template, the system database
// excluded (its schema is the migration's).
func (o *Ops) UpgradeDatabases(ctx context.Context) ([]string, error) {
	return PartitionBackend{O: o}.allDatabases(ctx)
}

// UpgradeRestorePointDatabase is the database that the restore point of the upgrade is taken in: the system database, which has the sharding extension and the catalog of every
// group (the database "postgres", which the extension tasks use, has no extension in a cluster that was just made: the first cluster run found it).
const UpgradeRestorePointDatabase = sysdb.Database

// UpgradeRestorePoint writes the restore point of the upgrade (a WAL marker of this cluster's own instances, not a backup).
func (o *Ops) UpgradeRestorePoint(ctx context.Context, name string) (string, error) {
	if o.clusterExtOverride != nil {
		return o.clusterExtOverride.RestorePoint(ctx, name)
	}
	if err := (pgClusterExt{o: o}).run(ctx, UpgradeRestorePointDatabase, `SELECT kingres.create_restore_point($1)`, name); err != nil {
		return "", err
	}
	return name, nil
}

// UpgradeThirdParty is the part of the extension step for the extensions of the registry of phase 15 (pgvector and the others): for each installed one, on every server, the package
// check of the extension steps (the files and the package are the ones the registry lists, KE003 and KE004 otherwise), and then the update to the default version of the package
// through the cluster-wide function of the extension steps when it is not there yet. A check that fails stops that extension (it is not updated) and is named; the others go on.
func (o *Ops) UpgradeThirdParty(ctx context.Context, dbs []string) error {
	var bad []string
	reader := o.extReaderOrDefault()
	for _, db := range dbs {
		st, err := reader.ServerState(ctx, o.ServerHost, db, nil)
		if err != nil {
			bad = append(bad, fmt.Sprintf("database %s: %v", db, err))
			continue
		}
		for _, e := range o.registry().Entries() {
			inst, there := st.Installed[e.Name]
			if !there || projectExtensions[e.Name] || !e.Installable() {
				continue
			}
			avail := st.Available[e.Name]
			op := extCheckOp{Database: db, Name: e.Name, Version: avail}
			failed := false
			check := func(server string, err error) {
				if err != nil {
					failed = true
					bad = append(bad, fmt.Sprintf("%s in %s on %s: %v", e.Name, db, server, err))
				}
			}
			check(o.ServerHost, o.packagesLocal(ctx, op))
			if o.Fanout != nil {
				for _, s := range o.others(ctx) {
					check(s.ID, o.Fanout.Apply(ctx, s.ID, ApplyExtensionPackages, op))
				}
			}
			if failed || avail == "" || avail == inst.Version {
				continue
			}
			if err := o.clusterExt().Update(ctx, db, e.Name, avail); err != nil {
				bad = append(bad, fmt.Sprintf("%s in %s: the update to %s failed: %v", e.Name, db, avail, err))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s", strings.Join(bad, "; "))
	}
	return nil
}
