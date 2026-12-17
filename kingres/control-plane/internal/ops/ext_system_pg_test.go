// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// After an image-only roll the system database keeps kingres_shard at the version of the release before, and kingres.promote_node refuses a node whose extension is not at the
// version of the library. The job moves it, on a real instance with the real extension scripts (0.12 to the default version of the package).
func TestIntegrationSystemDatabaseExtensionIsUpdated(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	var old, def string
	if err := c.QueryRow(ctx, `SELECT coalesce((SELECT version FROM pg_catalog.pg_available_extension_versions WHERE name = 'kingres_shard' AND version = '0.12'), ''),
		coalesce((SELECT default_version FROM pg_catalog.pg_available_extensions WHERE name = 'kingres_shard'), '')`).Scan(&old, &def); err != nil {
		t.Fatal(err)
	}
	if old == "" || def == "" || def == old {
		t.Skip("the installation does not have kingres_shard 0.12 and a newer default version")
	}
	if _, err := c.Exec(ctx, `CREATE DATABASE `+sysdb.Database); err != nil {
		t.Fatal(err)
	}
	sc := in.Connect(t, sysdb.Database)
	// the sharding extension is made in pg_catalog, as kingresd makes it: extguard finds the schema of any other place untrusted
	if _, err := sc.Exec(ctx, `CREATE EXTENSION kingres_shard VERSION '0.12' SCHEMA pg_catalog`); err != nil {
		t.Skipf("kingres_shard 0.12 cannot be made on this instance: %v", err)
	}
	version := func() string {
		var v string
		if err := sc.QueryRow(ctx, `SELECT extversion FROM pg_catalog.pg_extension WHERE extname = 'kingres_shard'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if version() != old {
		t.Fatalf("setup: %s", version())
	}
	res, err := o.UpdateSystemExtensions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version() != def || len(res.Updated) != 1 {
		t.Fatalf("after the job: %s, %+v", version(), res)
	}
	// a second pass changes nothing
	if res, err = o.UpdateSystemExtensions(ctx); err != nil || len(res.Updated) != 0 || version() != def {
		t.Fatalf("second pass: %+v %v %s", res, err, version())
	}

	// the same on the connection of the promoted instance (the failover): a version that is behind is moved, one that is current is left
	if _, err := sc.Exec(ctx, `DROP EXTENSION kingres_shard`); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Exec(ctx, `CREATE EXTENSION kingres_shard VERSION '0.12' SCHEMA pg_catalog`); err != nil {
		t.Fatal(err)
	}
	from, to, err := UpdateExtensionOnConn(ctx, sc, ExtShard)
	if err != nil || from != old || to != def || version() != def {
		t.Fatalf("on the connection: %q -> %q %v (%s)", from, to, err, version())
	}
	if from, to, err = UpdateExtensionOnConn(ctx, sc, ExtShard); err != nil || to != "" || from != "" {
		t.Fatalf("a current extension is left: %q -> %q %v", from, to, err)
	}
	if _, _, err = UpdateExtensionOnConn(ctx, sc, ExtLedger); err == nil {
		t.Fatal("the ledger is not handled here")
	}
}
