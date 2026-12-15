// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// stubCatalog makes a node table and add_node/remove_node of the extension's shape in the database "postgres" of in.
func stubCatalog(t *testing.T, in *pgtest.Instance, withStandby bool) *pgx.Conn {
	t.Helper()
	c := in.Connect(t, "postgres")
	for _, q := range []string{
		`CREATE SCHEMA kingres`,
		`CREATE TABLE kingres.node (node_id serial PRIMARY KEY, host text, port int, role text, group_id int)`,
		`INSERT INTO kingres.node (host, port, role, group_id) VALUES ('p1', 7001, 'primary', 0)`,
		`CREATE FUNCTION kingres.add_node(h text, p int, g int, r text) RETURNS int LANGUAGE sql AS
			'INSERT INTO kingres.node (host, port, role, group_id) VALUES (h, p, r, g) RETURNING node_id'`,
		`CREATE FUNCTION kingres.remove_node(n int) RETURNS void LANGUAGE sql AS 'DELETE FROM kingres.node WHERE node_id = n'`,
	} {
		if _, err := c.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if withStandby {
		if _, err := c.Exec(context.Background(), `INSERT INTO kingres.node (host, port, role, group_id) VALUES ('s1', 7101, 'standby', 1)`); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// FO-08: the read-back of a registration or a removal reads every primary of the catalog, not the coordinator only:
// a node that went silent at the very end (the extension still answers success) is found.
func TestTheReadBackOfARegistrationReadsEveryPrimary(t *testing.T) {
	ctx := context.Background()
	coord := pgtest.Start(t, nil)
	other := pgtest.Start(t, nil)
	stubCatalog(t, coord, false)
	oc := stubCatalog(t, other, false) // the other primary's copy of the catalog: it did not get the row
	r := &PGRegistrar{
		Conn: func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, coord.DSN("postgres")) },
		Remote: func(ctx context.Context, _ string, _ int) (*pgx.Conn, error) {
			return pgx.Connect(ctx, other.DSN("postgres"))
		},
	}
	e := Entry{ID: 7, Group: 1, Server: "s1", Port: 7101}
	if _, err := r.Register(ctx, e); err == nil || !strings.Contains(err.Error(), "not in the catalog of") {
		t.Fatalf("a registration that a primary did not receive was accepted: %v", err)
	}
	// the node got its part by now (what the repeat of the step finds): the registration is done
	if _, err := oc.Exec(ctx, `INSERT INTO kingres.node (node_id, host, port, role, group_id) VALUES (2, 's1', 7101, 'standby', 1)`); err != nil {
		t.Fatal(err)
	}
	if id, err := r.Register(ctx, e); err != nil || id != 2 {
		t.Fatalf("the repeat: %d %v", id, err)
	}
}

func TestTheReadBackOfARemovalReadsEveryPrimary(t *testing.T) {
	ctx := context.Background()
	coord := pgtest.Start(t, nil)
	other := pgtest.Start(t, nil)
	stubCatalog(t, coord, true)
	oc := stubCatalog(t, other, true) // the other primary still has the row
	r := &PGRegistrar{
		Conn: func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, coord.DSN("postgres")) },
		Remote: func(ctx context.Context, _ string, _ int) (*pgx.Conn, error) {
			return pgx.Connect(ctx, other.DSN("postgres"))
		},
	}
	e := Entry{ID: 7, Group: 1, Server: "s1", Port: 7101, CatalogNode: 2}
	if err := r.Unregister(ctx, e); err == nil || !strings.Contains(err.Error(), "still has") {
		t.Fatalf("a removal that a primary did not receive was accepted: %v", err)
	}
	if _, err := oc.Exec(ctx, `DELETE FROM kingres.node WHERE host = 's1'`); err != nil {
		t.Fatal(err)
	}
	if err := r.Unregister(ctx, e); err != nil {
		t.Fatalf("the repeat: %v", err)
	}
	// a row of the same host on another port is not this standby's to remove
	if _, err := coord.Connect(t, "postgres").Exec(ctx, `INSERT INTO kingres.node (host, port, role, group_id) VALUES ('s1', 7202, 'standby', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := r.Unregister(ctx, Entry{ID: 8, Group: 1, Server: "s1", Port: 7101, CatalogNode: 3}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := coord.Connect(t, "postgres").QueryRow(ctx, `SELECT count(*) FROM kingres.node WHERE port = 7202`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the row of another port was removed: %d %v", n, err)
	}
}

// F2-10: a primary on a dead server cannot be read and must not block the registration or the removal of a standby (a
// failover removes the standbys of the dead primary); a primary that answers is still read.
func TestADeadServerIsNotReadBack(t *testing.T) {
	ctx := context.Background()
	coord := pgtest.Start(t, nil)
	other := pgtest.Start(t, nil)
	stubCatalog(t, coord, true)
	stubCatalog(t, other, false) // the dead server's copy has not got the row and cannot be asked
	r := &PGRegistrar{
		Conn: func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, coord.DSN("postgres")) },
		Remote: func(ctx context.Context, _ string, _ int) (*pgx.Conn, error) {
			return pgx.Connect(ctx, other.DSN("postgres"))
		},
		Skip: func(host string) bool { return host == "p1" },
	}
	e := Entry{ID: 7, Group: 1, Server: "s1", Port: 7101}
	if id, err := r.Register(ctx, e); err != nil || id != 2 {
		t.Fatalf("a registration blocked by a dead server: %d %v", id, err)
	}
	r.Skip = nil
	if _, err := r.Register(ctx, e); err == nil {
		t.Fatal("a primary that is not skipped must still be read")
	}
}

// Issue 84: the catalog of a database that was made sharded by an older release holds its own server only. EnsurePrimaries registers every primary of
// the system catalog under its group id and address, leaves what is there alone, skips a dead server, and names a group that the catalog shows differently
// without touching it.
func TestEnsurePrimariesRegistersTheMissingPrimariesOfTheSystemCatalog(t *testing.T) {
	ctx := context.Background()
	sys := pgtest.Start(t, nil)
	dbi := pgtest.Start(t, nil)
	sc := stubCatalog(t, sys, false)
	for _, q := range []string{
		`INSERT INTO kingres.node (host, port, role, group_id) VALUES ('p2', 7002, 'primary', 1), ('p3', 7003, 'primary', 2)`,
	} {
		if _, err := sc.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	dc := stubCatalog(t, dbi, false) // only p1, as group 0
	r := &PGRegistrar{Conn: func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, sys.DSN("postgres")) }}
	// the registrar of the database (what in() makes, without the extension gate that the stub cannot pass)
	db := &PGRegistrar{Conn: func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, dbi.DSN("postgres")) }}
	// the extension gate of a database of a client is not part of this test: the stub has no extension
	got := func() string {
		var s string
		if err := dc.QueryRow(ctx, `SELECT coalesce(string_agg(group_id || ' ' || host || ':' || port || ' ' || role, ', ' ORDER BY group_id, node_id), '') FROM kingres.node`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	db.Skip = func(h string) bool { return h == "p3" }
	if err := db.ensurePrimaries(ctx, mustPrimaries(t, r, ctx)); err != nil {
		t.Fatal(err)
	}
	if want := "0 p1:7001 primary, 1 p2:7002 primary"; got() != want {
		t.Fatalf("a dead server must be skipped: %q, want %q", got(), want)
	}
	db.Skip = nil
	prim := mustPrimaries(t, r, ctx)
	if err := db.ensurePrimaries(ctx, prim); err != nil {
		t.Fatal(err)
	}
	want := "0 p1:7001 primary, 1 p2:7002 primary, 2 p3:7003 primary"
	if got() != want {
		t.Fatalf("after the repair: %q, want %q", got(), want)
	}
	if err := db.ensurePrimaries(ctx, prim); err != nil || got() != want {
		t.Fatalf("a second run changes nothing: %v %q", err, got())
	}
	// a group that the catalog shows with another primary is named, and left as it is
	if _, err := dc.Exec(ctx, `DELETE FROM kingres.node WHERE group_id = 2; INSERT INTO kingres.node (host, port, role, group_id) VALUES ('x', 9, 'primary', 2)`); err != nil {
		t.Fatal(err)
	}
	if err := db.ensurePrimaries(ctx, prim); err == nil || !strings.Contains(err.Error(), "x:9") || !strings.Contains(err.Error(), "p3:7003") {
		t.Fatalf("a conflicting group was not named: %v", err)
	}
	if got() != "0 p1:7001 primary, 1 p2:7002 primary, 2 x:9 primary" {
		t.Fatalf("a conflicting group was touched: %q", got())
	}
}

func mustPrimaries(t *testing.T, r *PGRegistrar, ctx context.Context) []catPrimary {
	t.Helper()
	p, err := r.systemPrimaries(ctx)
	if err != nil || len(p) != 3 {
		t.Fatalf("the system primaries: %v %v", p, err)
	}
	return p
}
