// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The plan of a mirror whose publication an older release made (no publish_generated_columns) names every generated column whose values are missing, asks for each by
// name at every verification level and leaves it out of the comparison; a cutover confirmed with a plan of an older release is not finished.
func TestCutoverNamesGeneratedColumnsThatAreNotCarried(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	ctx := context.Background()
	src := pgtest.Start(t, nil)
	sc := src.Connect(t, "postgres")
	for _, q := range []string{
		"CREATE SCHEMA app",
		"CREATE TABLE app.a (id int PRIMARY KEY, v text, g int GENERATED ALWAYS AS (length(v)) STORED)",
		"CREATE PUBLICATION " + cdcnative.SlotName(4) + " FOR TABLE app.a",
	} {
		if _, err := sc.Exec(ctx, q); err != nil {
			t.Fatal(q, ": ", err)
		}
	}
	open := func(context.Context, cdcstore.Mirror, cdcstore.Source) (CutoverSource, error) {
		c, err := pgx.Connect(ctx, src.DSN("postgres"))
		return &pgCutoverSource{c: c, mirror: 4}, err
	}
	d, rr, _ := nativeDriver("cutover")
	d.CutSource = open
	// the target of this test is the source's own database: it has the column
	d.Target = func(context.Context, string) (*pgx.Conn, error) { return pgx.Connect(ctx, src.DSN("postgres")) }
	fc := &fakeCutRecs{}
	d.Cut = fc
	m, s := rr.recs.m[4], rr.src

	cs, err := open(ctx, m, s)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	p, err := d.makePlan(ctx, m, cs, "alice")
	if err != nil {
		t.Fatal(err)
	}
	g := p.Plan.GeneratedNotCarried
	if len(g) != 1 || g[0].Table != "app.a" || g[0].Column != "g" || !p.Plan.GeneratedPlanned {
		t.Fatalf("generated: %+v", g)
	}
	if !slices.Equal(p.Plan.Tables[0].NotCompared, []string{"g"}) {
		t.Errorf("not compared: %v", p.Plan.Tables[0].NotCompared)
	}
	sh := p.Cat.Shapes["app.a"]
	for _, lv := range []cdcmap.VerifyLevel{cdcmap.LevelKeys, cdcmap.LevelChecksums} {
		if cols := digestColumns(lv, sh); slices.Contains(cols, "g") {
			t.Errorf("%s compares %v", lv, cols)
		}
	}
	dg, _ := p.Plan.Digest()
	ack := cdccutover.GeneratedAck("app.a", "g")
	err = cdccutover.CheckRequest(p.Plan, cdccutover.CutoverRequest{Confirm: cdccutover.ConfirmText, PlanDigest: dg, Acks: map[string]bool{}})
	if err == nil || !strings.Contains(err.Error(), ack) {
		t.Errorf("a request without the acknowledgement: %v", err)
	}
	if err := cdccutover.CheckRequest(p.Plan, cdccutover.CutoverRequest{Confirm: cdccutover.ConfirmText, PlanDigest: dg, Acks: map[string]bool{ack: true}}); err != nil {
		t.Error(err)
	}
	// the verification step refuses a column that the confirmed plan does not name
	if _, bad := unnamedGenerated(p.Plan, p.Cat); bad {
		t.Error("the plan names it")
	}
	if _, bad := unnamedGenerated(cdccutover.Plan{}, p.Cat); !bad {
		t.Error("a plan that does not name it passed")
	}
	// a cutover that an older release confirmed: nothing is removed
	old, _ := json.Marshal(cdccutover.Plan{DefaultsPlanned: true})
	if err := d.finishGenerated(ctx, m, s, cdcstore.Cutover{Plan: old}); err == nil || !strings.Contains(err.Error(), "nothing was removed") {
		t.Errorf("an old plan finished: %v", err)
	}
	now, _ := json.Marshal(p.Plan)
	if err := d.finishGenerated(ctx, m, s, cdcstore.Cutover{Plan: now}); err != nil {
		t.Error(err)
	}
}

func TestRunnerGeneratedReadsTheLinesOfTheRunner(t *testing.T) {
	got := runnerGenerated([]string{
		"dbo.orders: generated expression of column total (the target column is an ordinary column)",
		"dbo.orders: index ix",
	})
	if len(got) != 1 || got[0].Table != "dbo.orders" || got[0].Column != "total" {
		t.Fatalf("%+v", got)
	}
}

// A generated column made at the source after the mirror began is not on the target and changes nothing the reader watches: the verification and the finish refuse and
// name it, though the plan of the cutover names its values as not carried.
func TestCutoverRefusesAGeneratedColumnThatTheTargetDoesNotHave(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	ctx := context.Background()
	src := pgtest.Start(t, nil)
	sc := src.Connect(t, "postgres")
	if _, err := sc.Exec(ctx, "CREATE DATABASE target"); err != nil {
		t.Fatal(err)
	}
	tg := src.Connect(t, "target")
	for c, qs := range map[*pgx.Conn][]string{
		sc: {"CREATE SCHEMA app", "CREATE TABLE app.a (id int PRIMARY KEY, v text)", "CREATE PUBLICATION " + cdcnative.SlotName(4) + " FOR TABLE app.a",
			"ALTER TABLE app.a ADD COLUMN g int GENERATED ALWAYS AS (length(v)) STORED"},
		tg: {"CREATE SCHEMA app", "CREATE TABLE app.a (id int PRIMARY KEY, v text)"},
	} {
		for _, q := range qs {
			if _, err := c.Exec(ctx, q); err != nil {
				t.Fatal(q, ": ", err)
			}
		}
	}
	d, _, _ := nativeDriver("cutover")
	d.CutSource = func(context.Context, cdcstore.Mirror, cdcstore.Source) (CutoverSource, error) {
		c, err := pgx.Connect(ctx, src.DSN("postgres"))
		return &pgCutoverSource{c: c, mirror: 4}, err
	}
	d.Target = func(context.Context, string) (*pgx.Conn, error) { return pgx.Connect(ctx, src.DSN("target")) }
	plan, _ := json.Marshal(cdccutover.Plan{DefaultsPlanned: true, GeneratedPlanned: true, GeneratedNotCarried: []cdccutover.PlanGenerated{{Table: "app.a", Column: "g"}}})
	opts, _ := json.Marshal(cutOptions{Verification: "checksums"})
	cut := cdcstore.Cutover{Plan: plan, Options: opts}
	d.Cut = &fakeCutRecs{cut: cut}
	refused := func(err error) bool { return err != nil && strings.Contains(err.Error(), "has no column g") }
	if err := d.cutoverVerify(ctx, TaskInput{MirrorID: 4}); !refused(err) {
		t.Errorf("the verification: %v", err)
	}
	m, s, err := d.cutMirror(ctx, TaskInput{MirrorID: 4})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.finishGenerated(ctx, m, s, cut); !refused(err) {
		t.Errorf("the finish: %v", err)
	}
}
