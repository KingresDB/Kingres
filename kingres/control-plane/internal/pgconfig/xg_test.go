// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// Issue 99 (ADR 0085, design section 8, review finding H1): enforce is refused until every server has the gate objects, and the refusal names the servers.
func TestXgEnforceIsRefusedUntilEveryServerIsReady(t *testing.T) {
	if !isXgEnforce("Kingres_Shard.Serializable_Across_Groups", " Enforce ") || isXgEnforce(xgSetting, "warn") || isXgEnforce("work_mem", "enforce") {
		t.Fatal("isXgEnforce")
	}
	ready := map[string][]string{"s1": nil, "s2": {"shop (the gate objects of kingres_shard 0.15 are missing)"}, "s3": nil}
	l := &Leader{Self: "s1"}
	l.Call = func(ctx context.Context, server, method, path string, in, out any) error {
		if server == "s4" {
			return errors.New("unreachable")
		}
		req := in.(CheckRequest)
		if req.Name != xgSetting || req.Value != "enforce" || len(req.XgDatabases) != 1 || req.XgDatabases[0] != "shop" {
			t.Errorf("request %+v", req)
		}
		*(out.(*CheckResponse)) = CheckResponse{XgNotReady: ready[server]}
		return nil
	}
	servers := []srv{{ID: "s2"}, {ID: "s3"}}
	msg := l.xgRefusal(context.Background(), servers, []string{"shop"})
	if !strings.Contains(msg, "server s2: shop") || strings.Contains(msg, "s3") {
		t.Fatalf("refusal %q", msg)
	}
	if msg := l.xgRefusal(context.Background(), []srv{{ID: "s3"}}, []string{"shop"}); msg != "" {
		t.Fatalf("a ready cluster is refused: %q", msg)
	}
	if msg := l.xgRefusal(context.Background(), []srv{{ID: "s4"}}, []string{"shop"}); !strings.Contains(msg, "server s4") {
		t.Fatalf("an unreachable server must be named: %q", msg)
	}
	if msg := l.xgRefusal(context.Background(), servers, nil); msg != "" {
		t.Fatalf("no sharded database, nothing to refuse: %q", msg)
	}
}

// The question of one database on a real instance: a database without kingres_shard 0.15 is not ready, and the reason says so.
func TestXgNotReadyOnPlainDatabase(t *testing.T) {
	in := pgtest.Start(t, nil)
	c := in.Connect(t, "postgres")
	if why := xgNotReadyOn(context.Background(), c); !strings.Contains(why, "not installed") {
		t.Fatalf("a database without the extension must not be ready: %q", why)
	}
	if _, err := c.Exec(context.Background(), `CREATE SCHEMA kingres; CREATE FUNCTION kingres.xg_ready() RETURNS bool LANGUAGE sql AS 'SELECT false'`); err != nil {
		t.Fatal(err)
	}
	if why := xgNotReadyOn(context.Background(), c); !strings.Contains(why, "missing") {
		t.Fatalf("xg_ready() false must not be ready: %q", why)
	}
	if _, err := c.Exec(context.Background(), `CREATE OR REPLACE FUNCTION kingres.xg_ready() RETURNS bool LANGUAGE sql AS 'SELECT true'`); err != nil {
		t.Fatal(err)
	}
	if why := xgNotReadyOn(context.Background(), c); why != "" {
		t.Fatalf("xg_ready() true is ready: %q", why)
	}
}

// Review round 2 (R2-1): when the sharded databases cannot be listed, enforce is refused, never stored unchecked.
func TestXgTargetDatabasesFailsClosed(t *testing.T) {
	boom := errors.New("catalog unreachable")
	if _, err := xgTargetDatabases(LevelCluster, "", func() (map[string]bool, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("a listing error must be returned, got %v", err)
	}
	got, err := xgTargetDatabases(LevelDatabase, "shop", func() (map[string]bool, error) { return nil, boom })
	if err != nil || len(got) != 1 || got[0] != "shop" {
		t.Fatalf("database level needs no listing: %v %v", got, err)
	}
	got, err = xgTargetDatabases(LevelCluster, "", func() (map[string]bool, error) { return map[string]bool{"b": true, "a": true}, nil })
	if err != nil || len(got) != 2 || got[0] != "a" {
		t.Fatalf("cluster level lists the sharded databases: %v %v", got, err)
	}
}
