// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package pgconfig

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// P13R-04: the classification of hidden parameters fails closed. A real PostgreSQL always hides some parameters from
// an ordinary role, so an empty answer is an error (a role that cannot be assumed, a catalog that answered nothing),
// and so is a failed query; the caller then answers 503 instead of classifying with an empty set.
func TestHiddenFailsClosed(t *testing.T) {
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	ctx := context.Background()
	set, err := readSettings(ctx, c, "")
	if err != nil {
		t.Fatal(err)
	}
	h, err := hidden(ctx, c, set)
	if err != nil || len(h) == 0 {
		t.Fatalf("hidden: %v %v", h, err)
	}
	isHidden := map[string]bool{}
	for _, n := range h {
		isHidden[n] = true
	}
	var visible []Setting
	for _, s := range set {
		if !isHidden[s.Name] {
			visible = append(visible, s)
		}
	}
	if _, err := hidden(ctx, c, visible); err == nil {
		t.Error("an empty hidden set must be an error")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := hidden(cancelled, c, set); err == nil {
		t.Error("a failed query must be an error")
	}
}

// Issue 54 (ADR 0064, amendment of 0.5.5): on a real instance that preloads kingres_shard, PostgreSQL lists kingres_shard.serializable_across_groups, does not hide it
// from an ordinary role, and classifies it as settable for the cluster and for a database and for nothing narrower; a database-level value is written the way
// applyDatabases writes it and is read back.
func TestSerializableAcrossGroupsOnRealInstance(t *testing.T) {
	const name = "kingres_shard.serializable_across_groups"
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	ctx := context.Background()
	set, err := readSettings(ctx, c, "")
	if err != nil {
		t.Fatal(err)
	}
	h, err := hidden(ctx, c, set)
	if err != nil {
		t.Fatal(err)
	}
	hiddenSet := map[string]bool{}
	for _, n := range h {
		hiddenSet[n] = true
	}
	var s Setting
	for _, x := range set {
		if x.Name == name {
			s = x
		}
	}
	if s.Name == "" {
		t.Skip(name + " is not listed: the instance does not preload kingres_shard")
	}
	if hiddenSet[name] {
		t.Fatalf("%s is hidden from an ordinary role", name)
	}
	cl := Classify(s, hiddenSet[name])
	if cl.Kind != KindSettable || cl.ClusterOnly == "" || !cl.Allows(LevelCluster) || !cl.Allows(LevelDatabase) || cl.Allows(LevelServer) || cl.Allows(LevelServerGroup) {
		t.Fatalf("%s (context %s): %+v", name, s.Context, cl)
	}
	for _, v := range []string{"allow", "warn", "refuse"} {
		if r, err := Check(s, v); err != nil || r.Text != v {
			t.Errorf("%s: %+v %v", v, r, err)
		}
	}
	if _, err := Check(s, "forbid"); err == nil {
		t.Error("a value that is not allow, warn or refuse is accepted")
	}
	// the statement applyDatabases runs, as its format() builds it
	var stmt string
	if err := c.QueryRow(ctx, `SELECT pg_catalog.format('ALTER DATABASE %I SET %I TO %L', $1::text, $2::text, $3::text)`, "postgres", name, "refuse").Scan(&stmt); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, stmt); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
	var got string
	if err := c.QueryRow(ctx, `SELECT split_part(cfg, '=', 2) FROM pg_db_role_setting r JOIN pg_database d ON d.oid = r.setdatabase, unnest(r.setconfig) cfg WHERE d.datname = 'postgres' AND r.setrole = 0 AND cfg LIKE $1`, name+"=%").Scan(&got); err != nil || got != "refuse" {
		t.Errorf("stored %q (%v)", got, err)
	}
	if _, err := c.Exec(ctx, `ALTER DATABASE postgres RESET `+name); err != nil {
		t.Error(err)
	}
}
