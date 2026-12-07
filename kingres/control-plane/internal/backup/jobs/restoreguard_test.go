// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
)

// twoServers is the topology of two servers; every group runs on the server named by prim.
type twoServers struct {
	Peers
	prim map[int]string
}

func (twoServers) Servers(context.Context) ([]string, error) { return []string{"a", "b"}, nil }
func (t twoServers) Primaries(context.Context) (map[int]string, error) {
	return t.prim, nil
}

// fakeRestore answers the steps and the fences of a restore.
type fakeRestore struct {
	promoted map[string]bool // the server that says its restored instance was promoted
	fenceErr map[string]error
	steps    []string
	fences   []string
}

func (f *fakeRestore) Fence(_ context.Context, server string, req RestoreFenceRequest) (RestoreFenceReply, error) {
	f.fences = append(f.fences, server)
	return RestoreFenceReply{Server: server, Held: true}, f.fenceErr[server]
}

func (f *fakeRestore) RestoreStep(_ context.Context, server string, req RestoreStepRequest) (restoreinst.StepReply, error) {
	f.steps = append(f.steps, req.Step+"@"+server)
	return restoreinst.StepReply{Server: server, Promoted: req.Step == restoreinst.StepPromotedCheck && f.promoted[server]}, nil
}

// M9 of the review: before the rollback of a cluster moves a directory, every group is asked at its host whether the restored instance was promoted, so that a journal that is
// behind (a mirror write that did not arrive) cannot make a rollback over a promoted instance; and the promotion mark is written everywhere before a group is promoted.
func TestTheRollbackAsksEveryHostWhetherItsInstanceWasPromoted(t *testing.T) {
	spec := RepoSpec{}
	in := RestoreEndInput{RestoreID: 5, Cluster: true, Plan: restoreplan.Plan{Groups: []restoreplan.GroupPlan{
		{GroupID: 0, Backups: []string{"b"}}, {GroupID: 1, Backups: []string{"b"}}}}}
	fr := &fakeRestore{promoted: map[string]bool{}}
	tk := &Tasks{Peers: twoServers{prim: map[int]string{0: "a", 1: "b"}}, Restore: fr}
	if err := tk.checkPromotedOnHosts(context.Background(), in, spec); err != nil {
		t.Fatal(err)
	}
	if len(fr.steps) != 2 {
		t.Fatalf("every group is asked: %v", fr.steps)
	}
	// group 1 was promoted at b: the journal here knew nothing of it
	fr.promoted["b"] = true
	err := tk.checkPromotedOnHosts(context.Background(), in, spec)
	if err == nil || !strings.Contains(err.Error(), "restore_promoted") && !strings.Contains(err.Error(), "promoted") {
		t.Fatalf("a promoted group anywhere stops the rollback: %v", err)
	}
	// a group that has no primary is not guessed
	tk.Peers = twoServers{prim: map[int]string{0: "a"}}
	if err := tk.checkPromotedOnHosts(context.Background(), in, spec); err == nil {
		t.Fatal("a group without a primary was passed")
	}
}

func TestThePromotionMarkMustBeTakenByEveryServerBeforeAGroupIsPromoted(t *testing.T) {
	fr := &fakeRestore{fenceErr: map[string]error{"b": errors.New("the connection broke")}}
	tk := &Tasks{Peers: twoServers{prim: map[int]string{0: "a"}}, Restore: fr, DataDir: t.TempDir(), Self: "a"}
	r := &rcRun{t: tk, in: RestoreClusterInput{RestoreID: 5}, j: restorestate.Journal{RestoreID: 5, Kind: "cluster"}}
	r.j.MarkPromoted(1)
	err := r.saveStrict(context.Background())
	if err == nil || !strings.Contains(err.Error(), "b") {
		t.Fatalf("a mirror that did not take the mark: %v", err)
	}
	fr.fenceErr = nil
	if err := r.saveStrict(context.Background()); err != nil {
		t.Fatal(err)
	}
	// the journal on this server has the mark
	if j, ok, err := restorestate.ReadJournal(tk.DataDir); err != nil || !ok || !j.IsPromoted(1) {
		t.Fatalf("%+v %v %v", j, ok, err)
	}
}

func TestOnlyTheSwapOfAClusterRestoreAsksForTheHold(t *testing.T) {
	r := &rcRun{t: &Tasks{}, in: RestoreClusterInput{RestoreID: 5}}
	g := restoreplan.GroupPlan{GroupID: 1, Backups: []string{"b"}}
	for _, step := range []string{restoreinst.StepStop, restoreinst.StepPrepare, restoreinst.StepSwap, restoreinst.StepStart, restoreinst.StepPromote} {
		if got := r.req(g, step, RepoSpec{}).Hold; got != (step == restoreinst.StepSwap) {
			t.Errorf("step %s asks for the hold: %v", step, got)
		}
	}
}

type fakeRow struct {
	ok, rls *bool
	err     error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*(dest[0].(**bool)) = r.ok
	if len(dest) > 1 {
		*(dest[1].(**bool)) = r.rls
	}
	return nil
}

type fakeReader struct {
	row  fakeRow
	asks []string
}

func (f *fakeReader) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.asks = append(f.asks, sql)
	return f.row
}

// M8 of the review: a restore of a table or a database gives back old data, so a person who is not an administrator may restore only what the role may read now.
func TestARestoreOfATableOrDatabaseNeedsTheRightToReadWhatIsRestored(t *testing.T) {
	yes, no := true, false
	table := restoreplan.Request{Kind: restoreplan.KindTable, Database: "shop", Table: "public.orders", NewName: "orders_old"}
	db := restoreplan.Request{Kind: restoreplan.KindDatabase, Database: "shop", NewName: "shop2"}
	for name, c := range map[string]struct {
		req  restoreplan.Request
		row  fakeRow
		want bool
	}{
		"a table the role can read":    {table, fakeRow{ok: &yes}, true},
		"a table the role cannot read": {table, fakeRow{ok: &no}, false},
		"a table that is gone":         {table, fakeRow{err: pgx.ErrNoRows}, false},
		"a table under row security":   {table, fakeRow{ok: &yes, rls: &yes}, false},
		"a table without row security": {table, fakeRow{ok: &yes, rls: &no}, true},
		"a database the role owns":     {db, fakeRow{ok: &yes}, true},
		"a database of another owner":  {db, fakeRow{ok: &no}, false},
		"a database that is gone":      {db, fakeRow{err: pgx.ErrNoRows}, false},
	} {
		err := MayReadSource(context.Background(), &fakeReader{row: c.row}, c.req)
		if c.want && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !c.want && !isForbidden(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a failure of the query is not a refusal of the right
	if err := MayReadSource(context.Background(), &fakeReader{row: fakeRow{err: errors.New("the connection broke")}}, table); err == nil || strings.Contains(err.Error(), "forbidden") {
		t.Errorf("a broken session: %v", err)
	}
	// the kinds that are not a table or a database are not asked
	if err := MayReadSource(context.Background(), &fakeReader{}, restoreplan.Request{Kind: restoreplan.KindInstance}); err != nil {
		t.Error(err)
	}
}

func isForbidden(err error) bool {
	var f *failure
	return errors.As(err, &f) && f.code == "forbidden"
}

// N2 of the re-review: a promotion mark that a server did not take is taken off again, so that the journal does not say promoted for a promotion that was never made.
func TestAMarkThatNoServerTookIsTakenOffAgain(t *testing.T) {
	fr := &fakeRestore{fenceErr: map[string]error{"b": errors.New("the connection broke")}}
	tk := &Tasks{Peers: twoServers{prim: map[int]string{0: "a"}}, Restore: fr, DataDir: t.TempDir(), Self: "a"}
	r := &rcRun{t: tk, in: RestoreClusterInput{RestoreID: 5}, j: restorestate.Journal{RestoreID: 5, Kind: "cluster"}}
	if err := r.markPromoted(context.Background(), 0, 1); err == nil {
		t.Fatal("a mark that a server did not take was taken")
	}
	if j, ok, err := restorestate.ReadJournal(tk.DataDir); err != nil || !ok || len(j.Promoted) != 0 || len(r.j.Promoted) != 0 {
		t.Fatalf("the journal still says promoted: %+v %v %v", j, ok, err)
	}
	fr.fenceErr = nil
	if err := r.markPromoted(context.Background(), 0, 1); err != nil || !r.j.IsPromoted(1) {
		t.Fatalf("%v %+v", err, r.j)
	}
	ri := &riRun{t: tk, in: RestoreInstanceInput{RestoreID: 5, GroupID: 2}, j: restorestate.Journal{RestoreID: 5, Kind: "instance"}}
	fr.fenceErr = map[string]error{"b": errors.New("down")}
	if err := ri.markPromoted(context.Background(), 2); err == nil || ri.j.IsPromoted(2) {
		t.Fatalf("the instance restore: %v %+v", err, ri.j)
	}
}
