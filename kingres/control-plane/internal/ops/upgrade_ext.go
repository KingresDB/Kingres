// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"strings"
)

// The extensions of a release in the order of the guide (design section 9, step 8): the shard extension first, the columnar one before the time partitions, the sketch one, and the
// ledger one, which is updated here and nowhere else. A database that does not have an extension is not asked for it.
var UpgradeExtensionOrder = []string{"kingres_shard", ExtColumnar, ExtTimepart, ExtSketch, "kingres_ledger"}

// UpgradeExtensions runs the update path of the extension steps (ALTER EXTENSION ... UPDATE to the default version of the package of each server, nothing when it is there
// already) for each extension of order, in each database of dbs, on this server and on every other: the step of the upgrade that follows the point of no return. It does not
// stop at the first failure: every database and extension is tried, and the error names every one that failed. It is idempotent.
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
			if _, err := o.updateExtensionEverywhere(ctx, db, ext); err != nil {
				bad = append(bad, err.Error())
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

// UpgradeRestorePoint writes the restore point of the upgrade (a WAL marker of this cluster's own instances, not a backup).
func (o *Ops) UpgradeRestorePoint(ctx context.Context, name string) (string, error) {
	return o.clusterExt().RestorePoint(ctx, name)
}
