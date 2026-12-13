// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

type fakeObserver struct {
	res    *cdcframe.ObserveResult
	rows   []*cdcframe.Rows
	verify *cdcframe.ObserveResult
	asked  []cdcframe.VerifySpec
}

func (f *fakeObserver) Observe(context.Context, cdcstore.Mirror, cdcstore.Source, []string, []string) (*cdcframe.ObserveResult, error) {
	return f.res, nil
}

func (f *fakeObserver) ObserveVerify(_ context.Context, _ cdcstore.Mirror, _ cdcstore.Source, spec cdcframe.VerifySpec, onRows func(*cdcframe.Rows) error) (*cdcframe.ObserveResult, error) {
	f.asked = append(f.asked, spec)
	for _, r := range f.rows {
		if err := onRows(r); err != nil {
			return nil, err
		}
	}
	return f.verify, nil
}

func sp(s string) *string { return &s }

func parentStructure() *cce.Structure {
	return &cce.Structure{Table: cce.TableName{Schema: "shop", Name: "parent"}, Columns: []cce.Column{
		{Name: "id", Ordinal: 1, SourceType: "INT", Precision: 10, KeyOrdinal: 1},
		{Name: "name", Ordinal: 2, SourceType: "VARCHAR", Length: 20, Nullable: true},
	}}
}

func TestDbzCatalogAndDigestOfAMySQLTable(t *testing.T) {
	fo := &fakeObserver{res: &cdcframe.ObserveResult{
		Structures: []*cce.Structure{parentStructure()},
		Catalog: &cdcframe.Catalog{
			Sizes:       map[string]int64{"shop.parent": 16384},
			NotCarried:  []string{"shop.parent: index ix_name"},
			Sequences:   []cdcframe.CatalogSeq{{Name: "shop.parent.id", Table: "shop.parent", Column: "id", Kind: "autoIncrement", NextValue: sp("42"), Increment: 1, ColumnType: "int"}},
			ForeignKeys: []cdcframe.CatalogFK{{Name: "fk1", Table: "shop.parent", Columns: []string{"id"}, RefTable: "shop.other", RefColumns: []string{"id"}, OnDelete: "CASCADE", OnUpdate: "NO ACTION", Enforced: true}},
		}},
		rows:   []*cdcframe.Rows{{Rows: [][]*string{{sp("1"), sp("a")}, {sp("2"), nil}}, Last: true}},
		verify: &cdcframe.ObserveResult{Count: &cdcframe.Count{Rows: 2}}}
	d := &Driver{Observer: fo, Dbz: nil}
	src := &dbzCutSource{d: d, kind: cdcmap.MySQL, maps: map[string]map[string]colMap{}}
	rec := cdcstore.TableRecord{SourceSchema: "shop", SourceTable: "parent", TargetSchema: "shop", TargetTable: "parent", State: "streaming"}
	cat, err := src.Catalog(context.Background(), []cdcstore.TableRecord{rec})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Sequences) != 1 || !cat.Sequences[0].IsNext || *cat.Sequences[0].Value != 42 || cat.Sequences[0].ColType == "" || cat.Bytes["shop.parent"] != 16384 || len(cat.FKs) != 1 || cat.FKs[0].OnDelete != "CASCADE" || !cat.FKs[0].EnforcedBySource {
		t.Fatalf("%+v", cat)
	}
	sh := cat.Shapes["shop.parent"]
	if len(sh.Key) != 1 || sh.Key[0] != "id" {
		t.Fatalf("%+v", sh)
	}
	// checksums: both columns, hashed here; the digest equals the one made of the same canonical values
	dg, err := src.Digest(context.Background(), rec, sh, cdcmap.LevelChecksums)
	if err != nil {
		t.Fatal(err)
	}
	var want cdcmap.TableDigest
	want.AddValues([]*string{sp("1"), sp("a")})
	want.AddValues([]*string{sp("2"), nil})
	if dg != want {
		t.Fatalf("%+v want %+v", dg, want)
	}
	if fo.asked[0].Level != "checksums" || len(fo.asked[0].Columns) != 2 {
		t.Fatalf("%+v", fo.asked[0])
	}
	// counts: the source's count alone (the runner sends no rows)
	saved := fo.rows
	fo.rows = nil
	dg, err = src.Digest(context.Background(), rec, sh, cdcmap.LevelCounts)
	if err != nil || dg != (cdcmap.TableDigest{Rows: 2}) {
		t.Fatalf("%+v %v", dg, err)
	}
	fo.rows = saved
	// a count that differs from the rows sent is a read that was not consistent
	fo.verify = &cdcframe.ObserveResult{Count: &cdcframe.Count{Rows: 3}}
	if _, err := src.Digest(context.Background(), rec, sh, cdcmap.LevelKeys); err == nil {
		t.Fatal("must refuse an inconsistent read")
	}
}

func TestOnlyDb2FallsBackToTheQuietWindow(t *testing.T) {
	for k, want := range map[cdcmap.Kind]bool{cdcmap.DB2: true, cdcmap.MySQL: false, cdcmap.SQLServer: false, cdcmap.Oracle: false} {
		if got := (&dbzCutSource{kind: k}).ByQuietWindow(); got != want {
			t.Errorf("%s: %v", k, got)
		}
	}
	if CaptureInterval(cdcmap.DB2) == 0 || CaptureInterval(cdcmap.MySQL) != 0 {
		t.Fatal("capture intervals")
	}
}

func TestBinlogHeadBecomesTheOrderOfTheStream(t *testing.T) {
	o, ok := binlogOrder("mysql-bin.000003:210547")
	if !ok || len(o) != 12 || o[3] != 3 || o[9] != 3 || o[10] != 0x36 || o[11] != 0x73 {
		t.Fatalf("%x %v", o, ok)
	}
	if _, ok := binlogOrder("3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5"); ok {
		t.Fatal("a GTID set was read as binary log coordinates")
	}
}

func TestAVerificationThatWasNotOneSnapshotIsRememberedAndNeedsAQuietWindow(t *testing.T) {
	fo := &fakeObserver{
		res:    &cdcframe.ObserveResult{Structures: []*cce.Structure{parentStructure()}, Catalog: &cdcframe.Catalog{}},
		rows:   []*cdcframe.Rows{{Rows: [][]*string{{sp("1")}}, Last: true}},
		verify: &cdcframe.ObserveResult{Count: &cdcframe.Count{Rows: 1, OneSnapshot: true}}}
	d := &Driver{Observer: fo}
	src := &dbzCutSource{d: d, kind: cdcmap.SQLServer, maps: map[string]map[string]colMap{}}
	rec := cdcstore.TableRecord{SourceSchema: "shop", SourceTable: "parent", TargetSchema: "shop", TargetTable: "parent", State: "streaming"}
	cat, err := src.Catalog(context.Background(), []cdcstore.TableRecord{rec})
	if err != nil {
		t.Fatal(err)
	}
	sh := cat.Shapes["shop.parent"]
	if _, err := src.Digest(context.Background(), rec, sh, cdcmap.LevelKeys); err != nil || src.ReadNotOneSnapshot() {
		t.Fatalf("one snapshot: %v %v", err, src.ReadNotOneSnapshot())
	}
	fo.verify = &cdcframe.ObserveResult{Count: &cdcframe.Count{Rows: 1}} // a runner that omits the field reads as false
	if _, err := src.Digest(context.Background(), rec, sh, cdcmap.LevelKeys); err != nil || !src.ReadNotOneSnapshot() {
		t.Fatalf("not one snapshot: %v %v", err, src.ReadNotOneSnapshot())
	}
}

func TestProvenQuietRefusesWithoutAWatchedQuietStream(t *testing.T) {
	proofAt := time.Now().Add(-time.Minute)
	p := cce.Position{Kind: cce.KindSQLServer, Order: []byte{0, 0, 0, 9}}
	cut := cdcstore.Cutover{ProofAt: &proofAt, LevelTarget: posJSON(p)}
	src := &dbzCutSource{kind: cdcmap.SQLServer}
	m := cdcstore.Mirror{ID: 3}
	check := func(name string, d *Driver, cut cdcstore.Cutover, want string) {
		t.Helper()
		err := d.provenQuiet(context.Background(), m, cut, src)
		if err == nil || !strings.Contains(err.Error(), "not proven") || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "ALLOW_SNAPSHOT_ISOLATION") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	check("no stream", &Driver{}, cut, "cannot be observed")
	// a stream that this process started after the proof
	late := cdcrun.NewActivity(time.Now())
	check("started after the proof", &Driver{Stream: func(int64) *cdcrun.Activity { return late }}, cut, "did not watch")
	// a writer: a transaction above the point of the level
	w := cdcrun.NewActivity(proofAt.Add(-time.Hour))
	w.Beat(time.Now())
	w.Data(time.Now(), []byte{0, 0, 0, 10})
	check("a writer", &Driver{Stream: func(int64) *cdcrun.Activity { return w }}, cut, "arrived after the level")
	// a stream that has not beaten
	dead := cdcrun.NewActivity(proofAt.Add(-time.Hour))
	check("not alive", &Driver{Stream: func(int64) *cdcrun.Activity { return dead }}, cut, "not alive")
}

func TestSameOptionsSeesAStrongerLevel(t *testing.T) {
	a := cutOptions{Verification: "keys", Owner: "app"}
	b := cutOptions{Verification: "checksums", Owner: "app"}
	if !sameOptions(a, a) || sameOptions(a, b) {
		t.Fatal("a request with another level is another request")
	}
}

func TestTheOwnerOfTheTablesCannotBeAClusterRole(t *testing.T) {
	d := &Driver{ServiceRole: "svc"}
	for _, o := range []string{"kingres_mirror_4", "kingres_admin", "svc"} {
		if !d.ownerRefused(o) {
			t.Errorf("%s is refused", o)
		}
	}
	if d.ownerRefused("app_owner") {
		t.Error("an ordinary role is accepted")
	}
}
