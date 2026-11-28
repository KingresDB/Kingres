// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The seam of phase 15 against the real sharding extension (kingres_shard 0.10) on a real instance, with the entries of the registry that
// is shipped: kingresd finds the three functions, makes and drops pg_stat_statements through them, and the refusals of the extension come back as
// the problem codes of the tasks. A cluster of several nodes is the subject of the TAP tests of the extension (t/301); here the cluster has one.
func TestIntegrationClusterExtAgainstTheShardingExtension(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	var have bool
	if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_available_extension_versions WHERE name = 'kingres_shard' AND version = '0.10')`).Scan(&have); err != nil || !have {
		t.Skip("the installation has no kingres_shard 0.10")
	}
	// The sharding extension is made in pg_catalog, as kingresd makes it: extguard finds the schema of any other place untrusted.
	if _, err := c.Exec(ctx, `CREATE EXTENSION kingres_shard SCHEMA pg_catalog`); err != nil {
		t.Skipf("kingres_shard cannot be made on this instance: %v", err)
	}
	ce := o.clusterExt()
	ok, err := ce.Available(ctx, "postgres")
	if err != nil || !ok {
		t.Fatalf("the three functions are there: %v %v", ok, err)
	}

	// The registry that kingresd embeds is the registry that the library has compiled in.
	var rev string
	if err := c.QueryRow(ctx, `SELECT kingres.extension_registry_version()`).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if want := extregistry.Default().Revision(); rev != want {
		t.Errorf("the library has registry %s, kingresd has %s", rev, want)
	}

	// pg_stat_statements: listed, bundled with the server, needs the library in the preload list (the fixed head of the list has it).
	if err := ce.SwitchOn(ctx, "postgres", "pg_stat_statements", "", ""); err != nil {
		t.Fatalf("switch on: %v", err)
	}
	var row string
	if err := c.QueryRow(ctx, `SELECT version || ':' || state FROM kingres.extension_registry WHERE name = 'pg_stat_statements'`).Scan(&row); err != nil || !strings.HasSuffix(row, ":managed") {
		t.Fatalf("the row of the extension: %q %v", row, err)
	}
	if err := ce.SwitchOn(ctx, "postgres", "pg_stat_statements", "", ""); err != nil {
		t.Errorf("a repeat is not an error: %v", err)
	}
	if err := ce.Update(ctx, "postgres", "pg_stat_statements", strings.Split(row, ":")[0]); err != nil {
		t.Errorf("an update to the version it has: %v", err)
	}

	// What kingresd reads as the dependents of an extension agrees with the extension: the views and the rules of the views that the extension made are
	// its own, and are no dependents (pg_stat_statements has two views).
	if n, objs, err := (pgExtReader{o: o}).Dependents(ctx, "a", "postgres", "pg_stat_statements"); err != nil || n != 0 {
		t.Errorf("the dependents of an extension that nothing uses: %d %v %v", n, objs, err)
	}

	// The refusals come back as problem codes.
	for _, tc := range []struct {
		name string
		want problem.Code
		run  func() error
	}{
		{"unlisted", problem.ExtensionNotListed, func() error { return ce.SwitchOn(ctx, "postgres", "pg_trgm", "", "") }},
		{"refused", problem.ExtensionRefused, func() error { return ce.SwitchOn(ctx, "postgres", "citus", "", "") }},
		{"a version that is not listed", problem.ExtensionNotListed, func() error { return ce.SwitchOn(ctx, "postgres", "plpgsql", "9.9", "") }},
		{"an extension of KingresDB", problem.ExtensionRefused, func() error { return ce.SwitchOff(ctx, "postgres", "kingres_columnar") }},
	} {
		err := tc.run()
		var ee *extError
		if !errors.As(err, &ee) || ee.code != tc.want {
			t.Errorf("%s: %v, want the code %s", tc.name, err, tc.want)
		}
	}

	// Dependents: a view over pg_stat_statements keeps it; there is no cascade.
	if _, err := c.Exec(ctx, `CREATE VIEW public.p15_use AS SELECT calls FROM pg_stat_statements`); err != nil {
		t.Fatal(err)
	}
	err = ce.SwitchOff(ctx, "postgres", "pg_stat_statements")
	var ee *extError
	if !errors.As(err, &ee) || ee.code != problem.ExtensionHasDependents {
		t.Errorf("a dependent: %v", err)
	}
	if _, err := c.Exec(ctx, `DROP VIEW public.p15_use`); err != nil {
		t.Fatal(err)
	}
	if err := ce.SwitchOff(ctx, "postgres", "pg_stat_statements"); err != nil {
		t.Fatalf("switch off: %v", err)
	}
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_extension WHERE extname = 'pg_stat_statements'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("dropped: %d %v", n, err)
	}
	if err := c.QueryRow(ctx, `SELECT count(*) FROM kingres.extension_registry WHERE name = 'pg_stat_statements'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("its row is gone: %d %v", n, err)
	}
}
