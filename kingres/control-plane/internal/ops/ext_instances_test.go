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

// twoPrimariesService runs two primaries: EachWritable calls f once for each (the extension backend of a test ignores the connection).
type twoPrimariesService struct {
	primaryOnlyService
	skipCalls []string
}

func (s *twoPrimariesService) EachWritable(_ context.Context, db string, f func(*pgx.Conn) error) error {
	s.each = append(s.each, db)
	for i := 0; i < 2; i++ {
		if err := f(nil); err != nil {
			return err
		}
	}
	return nil
}

// Review of the fix of issue 90 (low): the update of an extension of KingresDB, by the extension job and by the update request, reaches every primary of the server, not
// only the home instance (which can be a standby), as the install does.
func TestExtensionUpdateReachesEveryPrimaryOfTheServer(t *testing.T) {
	svc := &twoPrimariesService{primaryOnlyService: primaryOnlyService{writable: true}}
	fe := newFakeExt()
	fe.installed[ExtTimepart] = "0.1"
	cb := &countingExt{fakeExt: fe}
	o := &Ops{ServerHost: "s1", Log: slog.New(slog.DiscardHandler), Service: svc, extBackendOverride: cb}
	if err := o.extUpgradeLocal(context.Background(), extensionOp{Database: "appdb", Extension: ExtTimepart}); err != nil {
		t.Fatal(err)
	}
	if len(svc.home) != 0 || len(svc.each) != 1 || cb.calls != 2 {
		t.Fatalf("home %v, primaries %v, installs %d", svc.home, svc.each, cb.calls)
	}
	fe.installed[ExtSketch] = "0.1"
	cb.calls = 0
	if err := o.extInstallLocal(context.Background(), extensionOp{Database: "appdb", Extension: ExtSketch}); err != nil {
		t.Fatal(err)
	}
	if cb.calls != 2 {
		t.Fatalf("installs %d", cb.calls)
	}
	// a server without a primary changes nothing (replication brings it)
	o.Service = &primaryOnlyService{}
	cb.calls = 0
	if err := o.extInstallLocal(context.Background(), extensionOp{Database: "appdb", Extension: ExtSketch}); err != nil || cb.calls != 0 {
		t.Fatalf("a server without a primary: %v, installs %d", err, cb.calls)
	}
}

// countingExt counts the calls of Install.
type countingExt struct {
	*fakeExt
	calls int
}

func (c *countingExt) Install(ctx context.Context, db, ext string) error {
	c.calls++
	return c.fakeExt.Install(ctx, db, ext)
}

// skippingService is twoPrimariesService whose third primary does not have the database.
type skippingService struct{ twoPrimariesService }

func (s *skippingService) EachWritableSkippingMissing(_ context.Context, db string, f func(*pgx.Conn) error) ([]int, error) {
	s.skipCalls = append(s.skipCalls, db)
	for i := 0; i < 2; i++ {
		if err := f(nil); err != nil {
			return nil, err
		}
	}
	return []int{3}, nil
}

// Review of 0.5.2 (L3): the update of an installed extension goes on to the other primaries when one has no copy of the database; the install keeps failing there.
func TestExtensionUpdateSkipsAPrimaryWithoutTheDatabaseButInstallDoesNot(t *testing.T) {
	svc := &skippingService{twoPrimariesService{primaryOnlyService: primaryOnlyService{writable: true}}}
	fe := newFakeExt()
	fe.installed[ExtTimepart] = "0.1"
	cb := &countingExt{fakeExt: fe}
	o := &Ops{ServerHost: "s1", Log: slog.New(slog.DiscardHandler), Service: svc, extBackendOverride: cb}
	if err := o.extUpgradeLocal(context.Background(), extensionOp{Database: "appdb", Extension: ExtTimepart}); err != nil {
		t.Fatal(err)
	}
	if len(svc.skipCalls) != 1 || len(svc.each) != 0 || cb.calls != 2 {
		t.Fatalf("skipping walks %v, strict walks %v, updates %d", svc.skipCalls, svc.each, cb.calls)
	}
	if err := o.extInstallLocal(context.Background(), extensionOp{Database: "appdb", Extension: ExtTimepart}); err != nil {
		t.Fatal(err)
	}
	if len(svc.skipCalls) != 1 || len(svc.each) != 1 {
		t.Fatalf("the install must use the strict walk: skipping %v, strict %v", svc.skipCalls, svc.each)
	}
}
