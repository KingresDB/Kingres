// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// primaryOnlyService is a server whose home instance is a standby but which runs a promoted primary of another group: ServiceConn (the home instance) is
// refused with 25006, the writable instances are asked for through EachWritable.
type primaryOnlyService struct {
	home, each []string
	writable   bool
}

func (s *primaryOnlyService) ServiceConn(_ context.Context, db string) (*pgx.Conn, error) {
	s.home = append(s.home, db)
	return nil, errors.New("cannot execute CREATE EXTENSION in a read-only transaction (SQLSTATE 25006)")
}
func (s *primaryOnlyService) HasWritable() bool { return s.writable }
func (s *primaryOnlyService) EachWritable(_ context.Context, db string, _ func(*pgx.Conn) error) error {
	s.each = append(s.each, db)
	return nil
}

// Review of 0.5.1 (finding 1): the extensions of a new database go into the primaries of the server, never to a home instance that is a standby; a server without a
// primary installs nothing (replication brings them).
func TestInstallExtensionsGoToThePrimariesNotTheHomeStandby(t *testing.T) {
	svc := &primaryOnlyService{writable: true}
	o := &Ops{ServerHost: "s1", Log: slog.New(slog.DiscardHandler), Service: svc}
	if err := o.installExtensions(context.Background(), "appdb", false, true); err != nil {
		t.Fatal(err)
	}
	if len(svc.home) != 0 || len(svc.each) != 1 || svc.each[0] != "appdb" {
		t.Fatalf("home instance asked %v, primaries asked %v", svc.home, svc.each)
	}
	svc = &primaryOnlyService{}
	o.Service = svc
	if err := o.installExtensions(context.Background(), "appdb", false, true); err != nil {
		t.Fatal(err)
	}
	if len(svc.home) != 0 || len(svc.each) != 0 {
		t.Fatalf("a server without a primary made connections: %v %v", svc.home, svc.each)
	}
}

func TestDuplicateKeyIsRecognised(t *testing.T) {
	if !isDuplicateKey(fmt.Errorf("installing: %w", &pgconn.PgError{Code: "23505"})) {
		t.Fatal("23505 not recognised")
	}
	if isDuplicateKey(&pgconn.PgError{Code: "25006"}) || isDuplicateKey(errors.New("x")) {
		t.Fatal("another error taken as a duplicate")
	}
}

type systemOnlyService struct {
	primaryOnlyService
	system int
}

func (s *systemOnlyService) SystemConn(context.Context) (*pgx.Conn, error) {
	s.system++
	return nil, errors.New("the system database is asked for")
}

// Review of 0.5.1 (second review, finding 2): the extensions of kingres_system go through the system connection of the server (the map primary, else the home
// instance), never through EachWritable, because the primaries of the other groups may have no kingres_system (3D000).
func TestSystemDatabaseExtensionsDoNotVisitEveryPrimary(t *testing.T) {
	svc := &systemOnlyService{primaryOnlyService: primaryOnlyService{writable: true}}
	o := &Ops{ServerHost: "s1", Log: slog.New(slog.DiscardHandler), Service: svc}
	err := o.installExtensions(context.Background(), sysdb.Database, false, true)
	if err == nil || svc.system != 1 || len(svc.each) != 0 || len(svc.home) != 0 {
		t.Fatalf("err %v, system %d, each %v, home %v", err, svc.system, svc.each, svc.home)
	}
	// another database still goes to every primary
	if err := o.installExtensions(context.Background(), "appdb", false, true); err != nil || len(svc.each) != 1 || svc.system != 1 {
		t.Fatalf("err %v, each %v, system %d", err, svc.each, svc.system)
	}
}
