// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The kinds of POST /clone/step that act on a private copy, on a real instance (PostgreSQL 18 or 19): copy, cancelcopy, drop-private, rename, catalog and props.

const privA = "kingres_clone_7_0123456789ab"
const privB = "kingres_clone_8_ba9876543210"

func stepDB(o *Ops, id int, kind, db string, p clonesnap.StepParams) (clonesnap.StepResult, error) {
	return o.CloneStepLocal(context.Background(), clonesnap.StepRequest{Kind: kind, Instance: id, Database: db, Params: p})
}

func TestIntegrationCloneStepPrivateKinds(t *testing.T) {
	o, in := pgOps(t)
	opsOn(o, map[int]*pgtest.Instance{11: in})
	prepareShop(t, in)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	exec1(t, c, `CREATE ROLE reader NOLOGIN`)
	exec1(t, c, `GRANT CONNECT ON DATABASE shop TO reader`)
	exec1(t, c, `ALTER DATABASE shop SET work_mem = '5MB'`)
	exec1(t, c, `ALTER ROLE app IN DATABASE shop SET statement_timeout = '3s'`)
	sc := in.Connect(t, "shop")
	exec1(t, sc, `CREATE TABLE items (id int PRIMARY KEY, v text)`)
	exec1(t, sc, `INSERT INTO items SELECT g, repeat('x', 50) FROM generate_series(1, 2000) g`)
	_ = sc.Close(ctx)

	// The properties of the source are readable (7.2), by the same read that the plan uses.
	r, err := stepDB(o, 11, clonesnap.StepInspect, "shop", clonesnap.StepParams{WithProps: true})
	if err != nil || r.Owner == "" {
		t.Fatalf("inspect with the properties: %+v %v", r, err)
	}
	var sawReader, sawWork, sawRoleSetting bool
	for _, g := range r.Grants {
		sawReader = sawReader || (g.Grantee == "reader" && len(g.Privileges) == 1 && g.Privileges[0] == "CONNECT")
	}
	for _, s := range r.Settings {
		sawWork = sawWork || (s.Role == "" && s.Name == "work_mem" && s.Value == "5MB")
		sawRoleSetting = sawRoleSetting || (s.Role == "app" && s.Name == "statement_timeout" && s.Value == "3s")
	}
	if !sawReader || !sawWork || !sawRoleSetting {
		t.Fatalf("grants and settings of the source: %+v", r)
	}

	// Refused before anything is run: a name that is not a private copy, a final name that has a private prefix, a strategy that does not exist.
	bad := []clonesnap.StepRequest{
		{Kind: clonesnap.StepCopy, Instance: 11, Database: "shop", Params: clonesnap.StepParams{Private: "plain", Strategy: clonesnap.StrategyFileCopy}},
		{Kind: clonesnap.StepCopy, Instance: 11, Database: "shop", Params: clonesnap.StepParams{Private: importdb.Prefix + "1_0123456789ab", Strategy: clonesnap.StrategyFileCopy}},
		{Kind: clonesnap.StepCopy, Instance: 11, Database: "shop", Params: clonesnap.StepParams{Private: privA, Strategy: "tar"}},
		{Kind: clonesnap.StepCopy, Instance: 11, Database: "shop", Params: clonesnap.StepParams{Private: privA, Strategy: clonesnap.StrategyFileCopy, Method: "reflink"}},
		{Kind: clonesnap.StepCopy, Instance: 11, Database: "postgres", Params: clonesnap.StepParams{Private: privA, Strategy: clonesnap.StrategyFileCopy}},
		{Kind: clonesnap.StepDropPrivate, Instance: 11, Database: "shop"},
		{Kind: clonesnap.StepRename, Instance: 11, Database: privA, Params: clonesnap.StepParams{To: privB, Direction: clonesnap.RenameTake}},
		{Kind: clonesnap.StepRename, Instance: 11, Database: privA, Params: clonesnap.StepParams{To: "shop2", Direction: "sideways"}},
		{Kind: clonesnap.StepRename, Instance: 11, Database: "shop", Params: clonesnap.StepParams{To: "shop3", Direction: clonesnap.RenameTake}},
		{Kind: clonesnap.StepProps, Instance: 11, Database: "shop", Params: clonesnap.StepParams{Private: privA}},
		{Kind: clonesnap.StepCancelCopy, Instance: 11, Database: "shop", Params: clonesnap.StepParams{Private: "shop"}},
	}
	for _, b := range bad {
		if _, err := o.CloneStepLocal(ctx, b); !errors.Is(err, ErrCloneStep) {
			t.Errorf("%+v must be refused: %v", b, err)
		}
	}

	// A copy of an open source is refused by PostgreSQL while a session is in it (55006) and the wait is over; the source is the closure's to make quiet.
	app, err := appConn(ctx, in, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stepDB(o, 11, clonesnap.StepCopy, "shop", clonesnap.StepParams{Private: privA, Strategy: clonesnap.StrategyFileCopy, Method: clonesnap.MethodCopy}); pgCode(err) != "55006" {
		t.Fatalf("a copy of a database that has a session: %v", err)
	}
	if st, _ := stepDB(o, 11, clonesnap.StepInspect, privA, clonesnap.StepParams{}); st.Exists {
		t.Fatal("a refused copy left a database behind")
	}
	// With a wait, the sessions that came in are ended and the statement repeated (the retry of phase C).
	r, err = stepDB(o, 11, clonesnap.StepCopy, "shop", clonesnap.StepParams{Private: privA, Strategy: clonesnap.StrategyFileCopy, Method: clonesnap.MethodCopy, WaitSeconds: 10})
	if err != nil {
		t.Fatalf("copy: %v", err)
	}
	if err := app.Ping(ctx); err == nil {
		t.Fatal("the retry of the copy must have ended the session of the source")
	}
	marker := importdb.Marker(privA)
	if !r.Exists || r.ConnLimit != 0 || r.Comment == nil || *r.Comment != marker || r.Pid == 0 || r.Size == 0 {
		t.Fatalf("the private copy: %+v", r)
	}
	// It is the database of the service role, marked, and refuses clients: the door of a private copy.
	if _, err := appConn(ctx, in, privA); pgCode(err) != "53300" {
		t.Fatalf("a client of the private copy: %v", err)
	}
	cc := in.Connect(t, privA)
	var n int
	if err := cc.QueryRow(ctx, `SELECT count(*) FROM items`).Scan(&n); err != nil || n != 2000 {
		t.Fatalf("the rows of the copy: %d %v", n, err)
	}
	_ = cc.Close(ctx)
	// Done twice is done once; a database of that name that is not marked is never taken for the copy.
	if _, err := stepDB(o, 11, clonesnap.StepCopy, "shop", clonesnap.StepParams{Private: privA, Strategy: clonesnap.StrategyWalLog}); err != nil {
		t.Fatalf("copy again: %v", err)
	}
	exec1(t, c, `CREATE DATABASE `+privB)
	if _, err := stepDB(o, 11, clonesnap.StepCopy, "shop", clonesnap.StepParams{Private: privB, Strategy: clonesnap.StrategyWalLog}); !errors.Is(err, errDatabaseExists) {
		t.Fatalf("a database of the private name that carries no marker: %v", err)
	}
	if _, err := stepDB(o, 11, clonesnap.StepDropPrivate, privB, clonesnap.StepParams{}); err == nil || !strings.Contains(err.Error(), "not made by a task") {
		t.Fatalf("an unmarked database must never be dropped: %v", err)
	}
	if st, _ := stepDB(o, 11, clonesnap.StepInspect, privB, clonesnap.StepParams{}); !st.Exists {
		t.Fatal("the unmarked database was dropped")
	}
	exec1(t, c, `DROP DATABASE `+privB)
	// A copy that nothing runs has nothing to cancel.
	if r, err := stepDB(o, 11, clonesnap.StepCancelCopy, "shop", clonesnap.StepParams{Private: privA}); err != nil || r.Cancelled != 0 {
		t.Fatalf("cancelcopy: %+v %v", r, err)
	}
	// The catalog of a database that has no shard catalog.
	if r, err := stepDB(o, 11, clonesnap.StepCatalog, privA, clonesnap.StepParams{}); err != nil || r.HasCatalog || len(r.Nodes) != 0 {
		t.Fatalf("catalog: %+v %v", r, err)
	}

	// The properties (N9): the grants and the settings of the source, on the private copy.
	props := &clonesnap.Props{
		Grants:   []clonesnap.Grant{{Grantee: "reader", Privileges: []string{"CONNECT"}}, {Grantee: "nobody_here", Privileges: []string{"CONNECT"}}},
		Settings: []clonesnap.Setting{{Name: "work_mem", Value: "5MB"}, {Role: "app", Name: "statement_timeout", Value: "3s"}, {Role: "gone", Name: "statement_timeout", Value: "1s"}},
	}
	if _, err := stepDB(o, 11, clonesnap.StepProps, privA, clonesnap.StepParams{Private: privA, Props: props}); err != nil {
		t.Fatalf("props: %v", err)
	}
	r, _ = stepDB(o, 11, clonesnap.StepInspect, privA, clonesnap.StepParams{WithProps: true})
	got := false
	for _, g := range r.Grants {
		got = got || g.Grantee == "reader"
	}
	if !got || len(r.Settings) != 2 || !r.Marked {
		t.Fatalf("the properties of the copy: %+v", r)
	}
	for _, evil := range []*clonesnap.Props{
		{Settings: []clonesnap.Setting{{Name: "work_mem; DROP DATABASE shop", Value: "1"}}},
		{Grants: []clonesnap.Grant{{Grantee: "reader", Privileges: []string{"ALL"}}}},
	} {
		if _, err := stepDB(o, 11, clonesnap.StepProps, privA, clonesnap.StepParams{Private: privA, Props: evil}); !errors.Is(err, ErrCloneStep) {
			t.Errorf("%+v must be refused: %v", evil, err)
		}
	}
	// Properties are put only on a database that carries the marker: the source is not touched.
	if _, err := stepDB(o, 11, clonesnap.StepProps, "shop", clonesnap.StepParams{Private: privA, Props: props}); err == nil {
		t.Fatal("props on a database that carries no marker")
	}

	// The rename (10.2 step 10): a final name that is taken by another database is refused, the rename is idempotent, and back needs the marker.
	if _, err := stepDB(o, 11, clonesnap.StepRename, privA, clonesnap.StepParams{To: "shop", Direction: clonesnap.RenameTake}); !errors.Is(err, errDatabaseExists) {
		t.Fatalf("a final name that is taken: %v", err)
	}
	r, err = stepDB(o, 11, clonesnap.StepRename, privA, clonesnap.StepParams{To: "shop2", Direction: clonesnap.RenameTake})
	if err != nil || !r.Renamed {
		t.Fatalf("rename: %+v %v", r, err)
	}
	if st, _ := stepDB(o, 11, clonesnap.StepInspect, privA, clonesnap.StepParams{}); st.Exists {
		t.Fatal("the private name is still there")
	}
	// The same call again: the database at the final name carries the marker and the service role owns it, so the rename is done.
	if r, err = stepDB(o, 11, clonesnap.StepRename, privA, clonesnap.StepParams{To: "shop2", Direction: clonesnap.RenameTake}); err != nil || r.Renamed {
		t.Fatalf("rename again: %+v %v", r, err)
	}
	r, err = stepDB(o, 11, clonesnap.StepRename, "shop2", clonesnap.StepParams{To: privA, Direction: clonesnap.RenameBack})
	if err != nil || !r.Renamed {
		t.Fatalf("rename back: %+v %v", r, err)
	}
	if _, err = stepDB(o, 11, clonesnap.StepRename, privA, clonesnap.StepParams{To: "shop2", Direction: clonesnap.RenameTake}); err != nil {
		t.Fatal(err)
	}

	// The opening (10.2 step 11): the owner, CONNECT and the limit; then the marker goes. An opened database is never put back.
	lim := 7
	open := &clonesnap.Props{Open: true, Owner: "app", ConnLimit: &lim}
	for i := 0; i < 2; i++ {
		if _, err := stepDB(o, 11, clonesnap.StepProps, "shop2", clonesnap.StepParams{Private: privA, Props: open}); err != nil {
			t.Fatalf("open (%d): %v", i, err)
		}
	}
	ac, err := appConn(ctx, in, "shop2")
	if err != nil {
		t.Fatalf("the owner connects to the opened database: %v", err)
	}
	_ = ac.Close(ctx)
	comment := "my clone"
	for i := 0; i < 2; i++ {
		if _, err := stepDB(o, 11, clonesnap.StepProps, "shop2", clonesnap.StepParams{Private: privA, Props: &clonesnap.Props{Finish: true, Comment: &comment}}); err != nil {
			t.Fatalf("finish (%d): %v", i, err)
		}
	}
	r, _ = stepDB(o, 11, clonesnap.StepInspect, "shop2", clonesnap.StepParams{WithProps: true})
	if r.Comment == nil || *r.Comment != comment || r.ConnLimit != 7 || r.Owner != "app" {
		t.Fatalf("the finished database: %+v", r)
	}
	if r, err = stepDB(o, 11, clonesnap.StepRename, "shop2", clonesnap.StepParams{To: privA, Direction: clonesnap.RenameBack}); err != nil || r.Renamed {
		t.Fatalf("an opened database must never be put back: %+v %v", r, err)
	}

	// drop-private: a marked copy goes (with a session in it), one that is not there is done.
	if _, err := stepDB(o, 11, clonesnap.StepCopy, "shop2", clonesnap.StepParams{Private: privB, Strategy: clonesnap.StrategyFileCopy, WaitSeconds: 10}); err != nil {
		t.Fatal(err)
	}
	pc := in.Connect(t, privB)
	_ = pc
	// list-private: the marked copy is listed, a database that has the prefix but no marker (made by a person) is not, and the step changes nothing.
	if _, err := c.Exec(ctx, `CREATE DATABASE kingres_clone_5_aaaaaaaaaaaa`); err != nil {
		t.Fatal(err)
	}
	lr, err := o.CloneStepLocal(ctx, clonesnap.StepRequest{Kind: clonesnap.StepListPrivate, Instance: 11})
	if err != nil || len(lr.Private) != 1 || lr.Private[0] != privB {
		t.Fatalf("list-private: %+v %v (want only %s)", lr.Private, err, privB)
	}
	if _, err := c.Exec(ctx, `DROP DATABASE kingres_clone_5_aaaaaaaaaaaa`); err != nil {
		t.Fatal(err)
	}
	r, err = stepDB(o, 11, clonesnap.StepDropPrivate, privB, clonesnap.StepParams{})
	if err != nil || !r.Renamed {
		t.Fatalf("drop-private: %+v %v", r, err)
	}
	if r, err = stepDB(o, 11, clonesnap.StepDropPrivate, privB, clonesnap.StepParams{}); err != nil || r.Renamed {
		t.Fatalf("drop-private again: %+v %v", r, err)
	}
}
