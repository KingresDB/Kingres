// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// dbCalls counts the sessions a registrar opens to each database (the instance has no extension, so each one is refused by the gate of the registrar and
// closed again: what is counted is which catalogs are looked at).
type dbCalls struct {
	mu sync.Mutex
	n  map[string]int
}

func (d *dbCalls) open(in *pgtest.Instance) func(context.Context, string) (*pgx.Conn, error) {
	return func(ctx context.Context, db string) (*pgx.Conn, error) {
		d.mu.Lock()
		if d.n == nil {
			d.n = map[string]int{}
		}
		d.n[db]++
		d.mu.Unlock()
		return pgx.Connect(ctx, in.DSN("postgres"))
	}
}

// Review of 0.5.1 (finding 1): switching sharding on in one database looks at the catalog of that database only. A catalog of another database that disagrees
// with the system catalog (a cluster that was upgraded from a release that numbered the groups per catalog) is not read there, so it cannot refuse the
// request; a refusal of the database itself names the database.
func TestEnsurePrimariesInReadsTheTargetDatabaseOnly(t *testing.T) {
	ctx := context.Background()
	sys := pgtest.Start(t, nil)
	stubCatalog(t, sys, false)
	var calls dbCalls
	r := &PGRegistrar{
		Conn:      func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, sys.DSN("postgres")) },
		Databases: func(context.Context) ([]string, error) { return []string{"a", "b"}, nil },
		DBConn:    calls.open(sys),
	}
	err := r.EnsurePrimariesIn(ctx, "a")
	if err == nil || !strings.Contains(err.Error(), "database a") {
		t.Fatalf("the refusal of the target database does not name it: %v", err)
	}
	if calls.n["a"] == 0 || calls.n["b"] != 0 {
		t.Fatalf("sessions opened: %v, want the target database only", calls.n)
	}
	if err := (&PGRegistrar{}).EnsurePrimariesIn(ctx, "a"); err != nil {
		t.Fatalf("a registrar without the means to open other databases: %v", err)
	}
}

// Review of 0.5.1 (finding 1, low 7): the registration of a standby in the catalogs of the databases does not register the primaries again (the leader does it
// once for the round, and Register for the single standby).
func TestEnsureEverywhereDoesNotRegisterThePrimariesAgain(t *testing.T) {
	ctx := context.Background()
	sys := pgtest.Start(t, nil)
	stubCatalog(t, sys, false)
	var calls dbCalls
	r := &PGRegistrar{
		Conn:      func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, sys.DSN("postgres")) },
		Databases: func(context.Context) ([]string, error) { return []string{"a"}, nil },
		DBConn:    calls.open(sys),
	}
	_ = r.EnsureEverywhere(ctx, Entry{ID: 1, Group: 1, Server: "s1", Port: 7101})
	if calls.n["a"] != 1 {
		t.Fatalf("%d sessions to the database, want the one of the standby's own registration", calls.n["a"])
	}
}
