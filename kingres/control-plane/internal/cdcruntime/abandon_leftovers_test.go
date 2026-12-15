// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// cutObjects is the list of objects of a mirror, as the store keeps it, for the tests of the abandon.
type cutObjects struct {
	CutRecords
	objs []cdcstore.Object
	put  []string
}

func (c *cutObjects) ListObjects(_ context.Context, _ int64, kind string) ([]cdcstore.Object, error) {
	var out []cdcstore.Object
	for _, o := range c.objs {
		if o.Kind == kind {
			out = append(out, o)
		}
	}
	return out, nil
}
func (c *cutObjects) PutObject(_ context.Context, _ int64, side, kind, name, state string) error {
	c.put = append(c.put, side+" "+kind+" "+name+" "+state)
	return nil
}

type unreachable struct{}

func (unreachable) Dialer(context.Context, cdcstore.Mirror) (cdcnative.Dialer, error) {
	return cdcnative.Dialer{Query: func(context.Context) (*pgx.Conn, error) { return nil, errors.New("connection refused") }}, nil
}

// A mirror whose preparation failed at its first statement has only the plan of the publication recorded; the abandon closes it and removes the mirror (it was a dead end:
// "The mirror still has 1 recorded objects").
func TestAbandonClosesWhatAFailedPreparationLeftAtASourceThatIsNotPostgres(t *testing.T) {
	d, rr, _ := nativeDriver("failed")
	rr.src = cdcstore.Source{Kind: "mysql"}
	cut := &cutObjects{objs: []cdcstore.Object{{Side: "source", Kind: "publication", Name: "kingres_mirror_4", State: "planned"}}}
	d.Cut = cut
	rr.left = 1
	// the fake counts what is left by what the driver has not closed
	if err := d.clearSourceLeftovers(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	if len(cut.put) != 0 || len(rr.objects) != 1 || rr.objects[0] != "source publication kingres_mirror_4 dropped" {
		t.Errorf("the record must be closed: cut %v run %v", cut.put, rr.objects)
	}
}

func TestAbandonKeepsTheMirrorWhenTheSourceCannotBeReached(t *testing.T) {
	d, rr, _ := nativeDriver("failed")
	d.Sources = unreachable{}
	cut := &cutObjects{objs: []cdcstore.Object{{Side: "source", Kind: "publication", Name: "kingres_mirror_4", State: "created"}}}
	d.Cut = cut
	err := run(t, d, KindAbandon, TaskInput{MirrorID: 4})
	if err == nil || !strings.Contains(err.Error(), "cannot be reached") {
		t.Fatalf("an unreachable source must be said: %v", err)
	}
	if len(rr.objects) != 0 || len(rr.deleted) != 0 {
		t.Errorf("nothing is closed or removed: %v %v", rr.objects, rr.deleted)
	}
}

func TestAbandonNeverTouchesTheSourceOfAnActiveMirror(t *testing.T) {
	d, rr, _ := nativeDriver("streaming")
	d.Sources = unreachable{}
	d.Cut = &cutObjects{objs: []cdcstore.Object{{Side: "source", Kind: "slot", Name: "kingres_mirror_4", State: "created"}}}
	if err := run(t, d, KindAbandon, TaskInput{MirrorID: 4}); err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Fatalf("an active mirror is refused before anything is dropped: %v", err)
	}
	if len(rr.objects) != 0 || len(rr.deleted) != 0 {
		t.Errorf("%v %v", rr.objects, rr.deleted)
	}
}

func TestAbandonWithNothingAtTheSourceIsAsBefore(t *testing.T) {
	d, rr, _ := nativeDriver("failed")
	d.Cut = &cutObjects{}
	if err := run(t, d, KindAbandon, TaskInput{MirrorID: 4}); err != nil || len(rr.deleted) != 1 {
		t.Fatalf("%v %v", err, rr.deleted)
	}
}

type liveSource struct{ url string }

func (l liveSource) Dialer(context.Context, cdcstore.Mirror) (cdcnative.Dialer, error) {
	return cdcnative.Dialer{Query: func(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, l.url) }}, nil
}

// With KINGRES_TEST_SOURCE_URL set to a PostgreSQL (wal_level logical, a superuser), the abandon drops the slot and the publications that a failed preparation left.
func TestAbandonDropsTheSlotAndThePublicationsAtARealSource(t *testing.T) {
	url := os.Getenv("KINGRES_TEST_SOURCE_URL")
	if url == "" {
		t.Skip("KINGRES_TEST_SOURCE_URL is not set")
	}
	ctx := context.Background()
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	name := cdcnative.SlotName(4)
	for _, s := range []string{
		"CREATE TABLE IF NOT EXISTS kingres_abandon_t (id int primary key)",
		"CREATE PUBLICATION " + name + " FOR TABLE kingres_abandon_t",
		"CREATE PUBLICATION " + cdcnative.InsertPublicationName(4) + " FOR TABLE kingres_abandon_t",
		"SELECT pg_create_logical_replication_slot('" + name + "', 'pgoutput')",
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatal(s, err)
		}
	}
	d, rr, _ := nativeDriver("failed")
	d.Sources = liveSource{url}
	d.Cut = &cutObjects{objs: []cdcstore.Object{
		{Side: "source", Kind: "publication", Name: name, State: "created"},
		{Side: "source", Kind: "slot", Name: name, State: "created"},
	}}
	if err := run(t, d, KindAbandon, TaskInput{MirrorID: 4}); err != nil {
		t.Fatal(err)
	}
	var pubs, slots int
	_ = c.QueryRow(ctx, "SELECT (SELECT count(*) FROM pg_publication WHERE pubname LIKE 'kingres_cdc_4%'), (SELECT count(*) FROM pg_replication_slots WHERE slot_name = $1)", name).Scan(&pubs, &slots)
	_, _ = c.Exec(ctx, "DROP TABLE kingres_abandon_t")
	if pubs != 0 || slots != 0 || len(rr.deleted) != 1 || len(rr.objects) != 2 {
		t.Errorf("publications %d, slots %d, deleted %v, closed %v", pubs, slots, rr.deleted, rr.objects)
	}
}

// A preparation that failed at the progress row (the target database was missing) left that row planned; the abandon closes the record and removes the mirror
// (it was a dead end: "The mirror still has 1 recorded objects").
func TestAbandonClosesAProgressRowThatWasPlannedAndNeverMade(t *testing.T) {
	d, rr, n := nativeDriver("failed")
	n.routeErr = errors.New("database does not exist")
	cut := &cutObjects{objs: []cdcstore.Object{{Side: "target", Kind: "progress_row", Name: "4", State: "planned"}}}
	d.Cut = cut
	if err := d.clearTargetProgress(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	if len(rr.objects) != 1 || rr.objects[0] != "target progress_row 4 dropped" {
		t.Errorf("the record must be closed: %v", rr.objects)
	}
}

func TestAbandonKeepsARowThatWasMadeWhenItCannotBeDeleted(t *testing.T) {
	d, rr, n := nativeDriver("failed")
	n.routeErr = errors.New("no router")
	d.Cut = &cutObjects{objs: []cdcstore.Object{{Side: "target", Kind: "progress_row", Name: "4", State: "created"}}}
	if err := d.clearTargetProgress(context.Background(), 4); err == nil || len(rr.objects) != 0 {
		t.Errorf("a made row stays recorded: %v %v", err, rr.objects)
	}
}

// A planned row is closed only on proof that nothing was made (3D000, 42P01); a transient error keeps the record, and so does a driver without a session on the target.
func TestAbandonKeepsAPlannedRowOnATransientError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		keep bool
	}{
		{"no leader", errors.New("no leader"), true},
		{"network", errors.New("connection reset by peer"), true},
		{"database missing code", &pgconn.PgError{Code: "3D000", Message: "x"}, false},
		{"relation missing code", &pgconn.PgError{Code: "42P01", Message: "x"}, false},
	} {
		d, rr, n := nativeDriver("failed")
		n.routeErr = tc.err
		d.Cut = &cutObjects{objs: []cdcstore.Object{{Side: "target", Kind: "progress_row", Name: "4", State: "planned"}}}
		err := d.clearTargetProgress(context.Background(), 4)
		if tc.keep && (err == nil || len(rr.objects) != 0) {
			t.Errorf("%s: the record must be kept: %v %v", tc.name, err, rr.objects)
		}
		if !tc.keep && (err != nil || len(rr.objects) != 1) {
			t.Errorf("%s: the record must be closed: %v %v", tc.name, err, rr.objects)
		}
	}
	d, rr, _ := nativeDriver("failed")
	d.Nodes = nil
	d.Cut = &cutObjects{objs: []cdcstore.Object{{Side: "target", Kind: "progress_row", Name: "4", State: "planned"}}}
	if err := d.clearTargetProgress(context.Background(), 4); err == nil || len(rr.objects) != 0 {
		t.Errorf("without a session the record must be kept: %v %v", err, rr.objects)
	}
}
