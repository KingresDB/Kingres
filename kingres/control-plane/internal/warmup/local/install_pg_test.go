// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup/local"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

func installServer(t *testing.T) (*local.Server, *fakeInstances) {
	t.Helper()
	in := pgtest.Start(t, nil)
	exec(t, in.Connect(t, "postgres"), "CREATE DATABASE shop")
	fi := &fakeInstances{t: t, in: in, opens: map[string]int{}}
	return &local.Server{Instances: fi, BusyWait: 50 * time.Millisecond}, fi
}

func has(t *testing.T, fi *fakeInstances, db, q string) bool {
	t.Helper()
	var ok bool
	if err := fi.in.Connect(t, db).QueryRow(context.Background(), q).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// The install: the check changes nothing, the create makes the schema and the extension with the mark of the task and revokes PUBLIC, a repeated
// create does nothing again, pg_buffercache goes to the reading database, and the undo drops only what this task made in the user database.
func TestInstallCreatesChecksAndUndoes(t *testing.T) {
	s, fi := installServer(t)
	ctx := context.Background()
	req := wire.WarmInstallRequest{Database: "shop", Phase: "check", TaskID: 41, ReadingDatabase: "postgres"}
	r := s.Install(ctx, req)
	if r.Code != "" || len(r.Installed) != 0 {
		t.Fatalf("check: %+v", r)
	}
	if has(t, fi, "shop", `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'kingres_warmup')`) {
		t.Fatal("the check created the schema")
	}
	req.Phase = "create"
	r = s.Install(ctx, req)
	if r.Code != "" || len(r.Installed) != 2 {
		t.Fatalf("create: %+v", r)
	}
	for _, in := range r.Installed {
		if !in.CreatedBySwitch || in.Schema != "kingres_warmup" || in.Version == "" {
			t.Errorf("installed %+v", in)
		}
	}
	if !has(t, fi, "shop", `SELECT EXISTS (SELECT 1 FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace WHERE e.extname = 'pg_prewarm' AND n.nspname = 'kingres_warmup')`) ||
		!has(t, fi, "postgres", `SELECT EXISTS (SELECT 1 FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace WHERE e.extname = 'pg_buffercache' AND n.nspname = 'kingres_warmup')`) {
		t.Fatal("the extensions are not where they belong")
	}
	if has(t, fi, "shop", `SELECT has_function_privilege('public', 'kingres_warmup.pg_prewarm(regclass, text, text, bigint, bigint)', 'EXECUTE')`) {
		t.Error("PUBLIC may still call pg_prewarm")
	}
	if !has(t, fi, "shop", `SELECT obj_description('kingres_warmup'::regnamespace, 'pg_namespace') = 'kingres warmup.install 41'`) {
		t.Error("the schema carries no mark of the task")
	}
	// A repeated create (the answer was lost) finds its own mark and reports what is there as made by this switch; nothing is created again.
	r = s.Install(ctx, req)
	if r.Code != "" || len(r.Installed) != 2 || !r.Installed[0].CreatedBySwitch {
		t.Errorf("repeated create: %+v", r)
	}
	// Another task finds the installation, trusted, and did not create it.
	other := req
	other.TaskID = 99
	if r = s.Install(ctx, other); r.Code != "" || r.Installed[0].CreatedBySwitch {
		t.Errorf("another task: %+v", r)
	}
	// The undo of another task drops nothing; the undo of this one drops the user database's part and keeps pg_buffercache.
	undo := wire.WarmInstallRequest{Database: "shop", Phase: "undo", TaskID: 99}
	if r = s.Install(ctx, undo); len(r.Installed) != 0 {
		t.Errorf("the undo of another task dropped %+v", r.Installed)
	}
	undo.TaskID = 41
	r = s.Install(ctx, undo)
	if len(r.Installed) != 1 || !r.Installed[0].Removed {
		t.Errorf("undo: %+v", r)
	}
	if has(t, fi, "shop", `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'kingres_warmup')`) {
		t.Error("the schema is still there after the undo")
	}
	if !has(t, fi, "postgres", `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_buffercache')`) {
		t.Error("the undo removed pg_buffercache of the reading database")
	}
}

// An installation that fails the trust check is not taken over and nothing is created; one in a schema of its own that passes is used as it is.
func TestInstallRefusesAnUntrustedInstallationAndUsesATrustedOne(t *testing.T) {
	s, fi := installServer(t)
	ctx := context.Background()
	c := fi.in.Connect(t, "shop")
	exec(t, c, "CREATE EXTENSION pg_prewarm SCHEMA public")
	exec(t, c, "CREATE ROLE tenant3")
	exec(t, c, "GRANT CREATE ON SCHEMA public TO tenant3")
	req := wire.WarmInstallRequest{Database: "shop", Phase: "check", TaskID: 1}
	if r := s.Install(ctx, req); r.Code != "extension_untrusted" {
		t.Errorf("untrusted check: %+v", r)
	}
	req.Phase = "create"
	if r := s.Install(ctx, req); r.Code != "extension_untrusted" || has(t, fi, "shop", `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'kingres_warmup')`) {
		t.Errorf("untrusted create: %+v", r)
	}
	// A hostile schema made in advance is refused before anything is created.
	exec(t, c, "DROP EXTENSION pg_prewarm")
	exec(t, c, "CREATE SCHEMA kingres_warmup")
	exec(t, c, "GRANT CREATE ON SCHEMA kingres_warmup TO tenant3")
	if r := s.Install(ctx, req); r.Code != "extension_untrusted" {
		t.Errorf("a schema made in advance: %+v", r)
	}
	exec(t, c, "DROP SCHEMA kingres_warmup")
	exec(t, c, "CREATE SCHEMA kingres_warmup")
	exec(t, c, "CREATE EXTENSION pg_prewarm SCHEMA kingres_warmup")
	req.Phase = "check"
	if r := s.Install(ctx, req); r.Code != "" || len(r.Installed) != 1 || r.Installed[0].CreatedBySwitch {
		t.Errorf("a trusted existing installation: %+v", r)
	}
	if r := s.Install(ctx, wire.WarmInstallRequest{Database: "shop", Phase: "nonsense"}); r.Code == "" {
		t.Error("an unknown phase was accepted")
	}
}

// (b) An existing trusted installation is used as it is, and the report says whether PUBLIC may still execute its functions; the one-click revoke
// takes EXECUTE from PUBLIC on the three functions, only when it is asked for, and only on a trusted installation; doing it again changes nothing.
func TestInstallReportsAndRevokesPublicExecuteOfAnExistingInstallation(t *testing.T) {
	s, fi := installServer(t)
	ctx := context.Background()
	c := fi.in.Connect(t, "shop")
	exec(t, c, "CREATE SCHEMA kingres_warmup")
	exec(t, c, "CREATE EXTENSION pg_prewarm SCHEMA kingres_warmup") // made by hand: PostgreSQL leaves the functions to PUBLIC
	const pub = `SELECT has_function_privilege('public', 'kingres_warmup.pg_prewarm(regclass, text, text, bigint, bigint)', 'EXECUTE')
		OR has_function_privilege('public', 'kingres_warmup.autoprewarm_start_worker()', 'EXECUTE') OR has_function_privilege('public', 'kingres_warmup.autoprewarm_dump_now()', 'EXECUTE')`
	if !has(t, fi, "shop", pub) {
		t.Fatal("the setup: PUBLIC has no EXECUTE on a hand-made installation")
	}
	req := wire.WarmInstallRequest{Database: "shop", Phase: "check", TaskID: 5}
	r := s.Install(ctx, req)
	if r.Code != "" || len(r.Installed) != 1 || r.Installed[0].PublicExecute == nil || !*r.Installed[0].PublicExecute || r.Installed[0].CreatedBySwitch {
		t.Fatalf("check: %+v", r)
	}
	req.Phase = "create"
	if r = s.Install(ctx, req); r.Installed[0].PublicExecute == nil || !*r.Installed[0].PublicExecute || !has(t, fi, "shop", pub) {
		t.Errorf("a create without the revoke changed the grants: %+v", r.Installed)
	}
	req.RevokePublic = true
	r = s.Install(ctx, req)
	if r.Code != "" || r.Installed[0].PublicExecute == nil || *r.Installed[0].PublicExecute || has(t, fi, "shop", pub) {
		t.Fatalf("the revoke: %+v", r)
	}
	if r = s.Install(ctx, req); r.Code != "" || *r.Installed[0].PublicExecute {
		t.Errorf("a second revoke: %+v", r)
	}
	// An untrusted installation is never touched: nothing is revoked from a schema that others may write.
	exec(t, c, "DROP EXTENSION pg_prewarm")
	exec(t, c, "DROP SCHEMA kingres_warmup")
	exec(t, c, "CREATE EXTENSION pg_prewarm SCHEMA public")
	exec(t, c, "CREATE ROLE tenant4")
	exec(t, c, "GRANT CREATE ON SCHEMA public TO tenant4")
	if r = s.Install(ctx, req); r.Code != "extension_untrusted" {
		t.Errorf("untrusted with the revoke: %+v", r)
	}
	if !has(t, fi, "shop", `SELECT has_function_privilege('public', 'public.pg_prewarm(regclass, text, text, bigint, bigint)', 'EXECUTE')`) {
		t.Error("the revoke touched an untrusted installation")
	}
	// What the switch itself creates is revoked from the start (publicExecute false).
	s2, fi2 := installServer(t)
	_ = fi2
	r = s2.Install(ctx, wire.WarmInstallRequest{Database: "shop", Phase: "create", TaskID: 6})
	if len(r.Installed) != 1 || r.Installed[0].PublicExecute == nil || *r.Installed[0].PublicExecute {
		t.Errorf("a fresh install: %+v", r.Installed)
	}
}

// Two switches that run at the same time both install pg_buffercache in the reading database. Each saw no schema kingres_warmup there and made it, and one of them failed with
// a duplicate key on pg_namespace (SQLSTATE 23505, console bug B3 of 0.5.4). The create is serialized per reading database and the second one finds what the first made.
func TestInstallOfTwoDatabasesAtOnceBothSucceed(t *testing.T) {
	s, fi := installServer(t)
	ctx := context.Background()
	reading := fi.in.Connect(t, "postgres")
	exec(t, reading, "CREATE DATABASE shop2")
	conns := map[string]*pgx.Conn{"shop": fi.in.Connect(t, "shop"), "shop2": fi.in.Connect(t, "shop2")}
	for round := 0; round < 5; round++ {
		exec(t, reading, "DROP EXTENSION IF EXISTS pg_buffercache")
		exec(t, reading, "DROP SCHEMA IF EXISTS kingres_warmup")
		for _, db := range []string{"shop", "shop2"} {
			c := conns[db]
			exec(t, c, "DROP EXTENSION IF EXISTS pg_prewarm")
			exec(t, c, "DROP SCHEMA IF EXISTS kingres_warmup")
		}
		var wg sync.WaitGroup
		res := make([]wire.WarmInstallResponse, 2)
		for i, db := range []string{"shop", "shop2"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res[i] = s.Install(ctx, wire.WarmInstallRequest{Database: db, Phase: "create", TaskID: int64(100 + i), ReadingDatabase: "postgres"})
			}()
		}
		wg.Wait()
		for i, r := range res {
			if r.Code != "" || len(r.Installed) != 2 {
				t.Fatalf("round %d, install %d: %+v", round, i, r)
			}
		}
		var present bool
		if err := reading.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_buffercache')").Scan(&present); err != nil || !present {
			t.Fatalf("round %d: pg_buffercache is missing", round)
		}
	}
}
