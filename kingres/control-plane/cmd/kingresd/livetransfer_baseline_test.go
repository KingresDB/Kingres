// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func TestBaselineDifferences(t *testing.T) {
	b := liveBaseline{Structure: map[string]string{"public.a": "1", "public.b": "2"}, Endpoints: map[string][]string{"0": {"h1:5432", "h2:5432"}, "1": {"h3:5432"}}}
	same := liveBaseline{Structure: map[string]string{"public.a": "1", "public.b": "2"}, Endpoints: map[string][]string{"0": {"h1:5432", "h2:5432"}, "1": {"h3:5432"}}}
	if got := b.changedTables(same); len(got) != 0 || b.endpointsStale(same) {
		t.Errorf("identical: %v", got)
	}
	changed := liveBaseline{Structure: map[string]string{"public.a": "1", "public.b": "9", "public.c": "3"}}
	if got := b.changedTables(changed); !reflect.DeepEqual(got, []string{"public.b", "public.c"}) {
		t.Errorf("changed and added: %v", got)
	}
	gone := liveBaseline{Structure: map[string]string{"public.a": "1"}}
	if got := b.changedTables(gone); !reflect.DeepEqual(got, []string{"public.b"}) {
		t.Errorf("dropped table: %v", got)
	}
	for name, now := range map[string]map[string][]string{
		"an instance added":   {"0": {"h1:5432", "h2:5432", "h4:5432"}, "1": {"h3:5432"}},
		"an instance moved":   {"0": {"h1:5432", "h9:5432"}, "1": {"h3:5432"}},
		"a group missing":     {"0": {"h1:5432", "h2:5432"}},
		"a group added":       {"0": {"h1:5432", "h2:5432"}, "1": {"h3:5432"}, "2": {"h5:5432"}},
		"an instance dropped": {"0": {"h1:5432"}, "1": {"h3:5432"}},
	} {
		if !b.endpointsStale(liveBaseline{Endpoints: now}) {
			t.Errorf("%s: not stale", name)
		}
	}
}

func TestTheEndpointsAreSortedSoTheOrderOfTheTopologyIsNotAChange(t *testing.T) {
	a := endpointsOf([]livetransfer.GroupPlan{{Group: 1, Endpoints: []livetransfer.Endpoint{{Host: "b", Port: 1}, {Host: "a", Port: 1}}}})
	b := endpointsOf([]livetransfer.GroupPlan{{Group: 1, Endpoints: []livetransfer.Endpoint{{Host: "a", Port: 1}, {Host: "b", Port: 1}}}})
	if !reflect.DeepEqual(a, b) || a["1"][0] != "a:1" {
		t.Errorf("%v %v", a, b)
	}
}

func TestSplitName(t *testing.T) {
	if r := splitName("public.orders"); r.Schema != "public" || r.Name != "orders" {
		t.Errorf("%+v", r)
	}
}

type countingWorld struct {
	reads int
	base  liveBaseline
	err   error
}

func (w *countingWorld) Pinned(context.Context, string, livePin) (liveCluster, error) {
	return liveCluster{}, w.err
}
func (w *countingWorld) Observe(context.Context, string, liveCluster) (liveBaseline, error) {
	w.reads++
	return w.base, nil
}

func TestTheBaselineOfNowIsReadOncePerTwoMinutesPerTransfer(t *testing.T) {
	w := &countingWorld{base: liveBaseline{Structure: map[string]string{"public.a": "1"}}}
	stored := liveBaseline{Structure: map[string]string{"public.a": "0"}}
	clock := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	r := &baselineReader{
		read: func(context.Context, int64) (string, *livePin, *liveBaseline, error) {
			return "app", &livePin{}, &stored, nil
		},
		world: w, ttl: 2 * time.Minute, now: func() time.Time { return clock }}
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		s, now, ok, err := r.Compare(ctx, 1)
		if err != nil || !ok || len(s.changedTables(now)) != 1 {
			t.Fatalf("%v %v", err, ok)
		}
	}
	if w.reads != 1 {
		t.Errorf("a pass every 30 seconds read the schema %d times", w.reads)
	}
	if _, _, _, err := r.Compare(ctx, 2); err != nil || w.reads != 2 {
		t.Errorf("another transfer shares the cache: reads %d", w.reads)
	}
	clock = clock.Add(2*time.Minute + time.Second)
	if _, _, _, err := r.Compare(ctx, 1); err != nil || w.reads != 3 {
		t.Errorf("the entry did not expire: reads %d", w.reads)
	}
}

func TestATransferWithoutABaselineOrWithAWorldThatFailsReportsNothingOrTheError(t *testing.T) {
	w := &countingWorld{}
	none := &baselineReader{read: func(context.Context, int64) (string, *livePin, *liveBaseline, error) { return "app", nil, nil, nil }, world: w, ttl: time.Minute}
	rd := &liveReaders{baselines: none}
	if got, err := rd.StructureChanged(context.Background(), 1); got != nil || err != nil || w.reads != 0 {
		t.Errorf("%v %v %d", got, err, w.reads)
	}
	if stale, err := rd.HintStale(context.Background(), 1); stale || err != nil {
		t.Errorf("%v %v", stale, err)
	}
	if got, err := (&liveReaders{}).StructureChanged(context.Background(), 1); got != nil || err != nil {
		t.Errorf("no reader: %v %v", got, err)
	}
	boom := errors.New("group lost")
	w.err = boom
	failing := &baselineReader{read: func(context.Context, int64) (string, *livePin, *liveBaseline, error) {
		return "app", &livePin{}, &liveBaseline{}, nil
	}, world: w, ttl: time.Minute}
	rd = &liveReaders{baselines: failing}
	if _, err := rd.StructureChanged(context.Background(), 1); !errors.Is(err, boom) {
		t.Errorf("%v", err)
	}
	if _, err := rd.HintStale(context.Background(), 1); !errors.Is(err, boom) {
		t.Errorf("%v", err)
	}
}

func TestTheReadersTellTheChangedTablesAndTheStaleInstances(t *testing.T) {
	w := &countingWorld{base: liveBaseline{Structure: map[string]string{"public.a": "2", "public.b": "2"}, Endpoints: map[string][]string{"0": {"x:1", "y:1"}}}}
	stored := liveBaseline{Structure: map[string]string{"public.a": "1", "public.b": "2"}, Endpoints: map[string][]string{"0": {"x:1"}}}
	rd := &liveReaders{baselines: &baselineReader{read: func(context.Context, int64) (string, *livePin, *liveBaseline, error) {
		return "app", &livePin{}, &stored, nil
	}, world: w, ttl: time.Minute}}
	got, err := rd.StructureChanged(context.Background(), 1)
	if err != nil || !reflect.DeepEqual(got, []livetransfer.TableRef{{Schema: "public", Name: "a"}}) {
		t.Errorf("%v %v", got, err)
	}
	if stale, err := rd.HintStale(context.Background(), 1); err != nil || !stale {
		t.Errorf("%v %v", stale, err)
	}
}

func TestTheStepsOfAPushThatThisVersionDoesNotOfferKeepTheirRefusalWithAReason(t *testing.T) {
	var p *problem.Problem
	h := liveHooks{}
	for _, st := range []livetransfer.StepID{livetransfer.StepPreflightRead, livetransfer.StepPrepareRecheck, livetransfer.StepCutVerify} {
		err := h.Check(context.Background(), st, livetransfer.TaskInput{TransferID: 1})
		if !errors.As(err, &p) || p.Code != problem.UnsupportedOp || !contains(p.Detail, string(st)) {
			t.Errorf("%s: %v", st, err)
		}
	}
	var got int64
	h.recheck = func(_ context.Context, id int64) error { got = id; return nil }
	if err := h.Check(context.Background(), livetransfer.StepPrepareRecheck, livetransfer.TaskInput{TransferID: 7}); err != nil || got != 7 {
		t.Errorf("recheck: %v %d", err, got)
	}
	if err := h.Check(context.Background(), livetransfer.StepPreflightRead, livetransfer.TaskInput{TransferID: 7}); err == nil {
		t.Error("another step was served by the recheck")
	}
}

func TestTheAccessRulesApplyWritesNothingAndRemoveDeletesTheRowOfTheTransferOnly(t *testing.T) {
	var sqls []string
	var args [][]any
	h := liveHooks{records: livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		return f(&execTx{sql: &sqls, args: &args})
	}}}
	if err := h.Rules(context.Background(), livetransfer.TaskInput{TransferID: 4}, true); err != nil || len(sqls) != 0 {
		t.Errorf("apply: %v %v", err, sqls)
	}
	if err := h.Rules(context.Background(), livetransfer.TaskInput{TransferID: 4}, false); err != nil || len(sqls) != 1 || args[0][0] != int64(4) {
		t.Errorf("remove: %v %v %v", err, sqls, args)
	}
	if !contains(sqls[0], "DELETE FROM kingres_cp.live_transfer_access WHERE transfer_id = $1") {
		t.Errorf("%s", sqls[0])
	}
	if err := (liveHooks{}).Rules(context.Background(), livetransfer.TaskInput{TransferID: 4}, false); err != nil {
		t.Errorf("no records: %v", err)
	}
}

// execTx records the statements of a transaction that only executes.
type execTx struct {
	pgx.Tx
	sql  *[]string
	args *[][]any
}

func (t *execTx) Exec(_ context.Context, sql string, a ...any) (pgconn.CommandTag, error) {
	*t.sql = append(*t.sql, sql)
	*t.args = append(*t.args, a)
	return pgconn.NewCommandTag("DELETE 0"), nil
}

// A pinned table that is no longer in the schema is a change, not an error; at the start it is an error (review N3).
func TestAPinnedTableThatIsGoneIsAChangeWhenObservedAndAnErrorAtTheStart(t *testing.T) {
	w := clusterWorld{structure: func(context.Context, string) (string, string, error) { return "", "", nil }}
	c := liveCluster{Tables: []livetransfer.Table{{Schema: "public", Name: "gone", Kind: livetransfer.KindHash}}, Groups: []livetransfer.GroupPlan{{Group: 0}}}
	if _, err := w.Baseline(context.Background(), "app", c); err == nil {
		t.Error("the start accepted a table that is not in the schema")
	}
	now, err := w.Observe(context.Background(), "app", c)
	if err != nil || now.Structure["public.gone"] != unreadableStructure {
		t.Fatalf("%v %v", now, err)
	}
	stored := liveBaseline{Structure: map[string]string{"public.gone": "abc", supportStructureKey: now.Structure[supportStructureKey]}}
	if got := stored.changedTables(now); !reflect.DeepEqual(got, []string{"public.gone"}) {
		t.Errorf("%v", got)
	}
}

type pinCounting struct {
	pins int
	err  error
}

func (w *pinCounting) Pinned(context.Context, string, livePin) (liveCluster, error) {
	w.pins++
	return liveCluster{}, w.err
}
func (w *pinCounting) Observe(context.Context, string, liveCluster) (liveBaseline, error) {
	return liveBaseline{}, nil
}

// A reading that failed is not tried again at every pass (review N5).
func TestAFailedReadingOfTheBaselineIsNotTriedAgainBeforeTheBackoff(t *testing.T) {
	w := &pinCounting{err: errors.New("no primary")}
	clock := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	stored := liveBaseline{}
	r := &baselineReader{read: func(context.Context, int64) (string, *livePin, *liveBaseline, error) {
		return "app", &livePin{}, &stored, nil
	},
		world: w, ttl: time.Hour, now: func() time.Time { return clock }}
	for i := 0; i < 5; i++ {
		clock = clock.Add(30 * time.Second)
		if _, _, _, err := r.Compare(context.Background(), 1); err == nil {
			t.Fatal("no error")
		}
	}
	if w.pins != 1 {
		t.Errorf("the failing reading was tried %d times in 2.5 minutes", w.pins)
	}
	clock = clock.Add(failBackoff)
	_, _, _, _ = r.Compare(context.Background(), 1)
	if w.pins != 2 {
		t.Errorf("not tried again after the backoff: %d", w.pins)
	}
}

// F5: the groups of the recheck of the prepare. A group that is in only one of the two readings counts as changed, whichever one it is.
func TestChangedForPrepareNamesAGroupThatWasAddedOrRemovedAndAMovedPrimary(t *testing.T) {
	b := liveBaseline{Primaries: map[string]string{"0": "a:1", "1": "b:1"}}
	for name, c := range map[string]struct {
		now  map[string]string
		want string
	}{
		"same":            {map[string]string{"0": "a:1", "1": "b:1"}, ""},
		"a group went":    {map[string]string{"0": "a:1"}, "1"},
		"a group came":    {map[string]string{"0": "a:1", "1": "b:1", "2": "c:1"}, "2"},
		"a moved primary": {map[string]string{"0": "a:1", "1": "d:1"}, "1"},
		"all changed":     {map[string]string{"3": "c:1"}, "0,1,3"},
	} {
		if got := strings.Join(b.changedForPrepare(liveBaseline{Primaries: c.now}), ","); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	// a baseline without primaries compares every instance
	old := liveBaseline{Endpoints: map[string][]string{"0": {"a:1", "b:1"}}}
	if got := old.changedForPrepare(liveBaseline{Endpoints: map[string][]string{"0": {"a:1"}}}); len(got) != 1 {
		t.Errorf("an older baseline: %v", got)
	}
}

// F6: the primaries come from a real plan of the world (the first endpoint is the primary, the standbys follow), and the baseline survives its JSON, an older one without
// primaries included.
func TestPrimariesOfAPlanAndTheJSONOfTheBaseline(t *testing.T) {
	groups := []livetransfer.GroupPlan{
		{Group: 0, Endpoints: []livetransfer.Endpoint{{Host: "s2", Port: 20005}, {Host: "s1", Port: 28033}, {Host: "s3", Port: 28034}}},
		{Group: 1, Endpoints: []livetransfer.Endpoint{{Host: "s1", Port: 20002}}},
		{Group: 2},
	}
	b := liveBaseline{Structure: map[string]string{"public.t": "x"}, Endpoints: endpointsOf(groups), Primaries: primariesOf(groups)}
	if b.Primaries["0"] != "s2:20005" || b.Primaries["1"] != "s1:20002" || len(b.Primaries) != 2 {
		t.Fatalf("primaries %v", b.Primaries)
	}
	if got := strings.Join(b.Endpoints["0"], " "); got != "s1:28033 s2:20005 s3:28034" {
		t.Errorf("endpoints %q", got)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var back liveBaseline
	if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(b, back) {
		t.Fatalf("round trip: %v\n%+v\n%+v", err, b, back)
	}
	var old liveBaseline
	if err := json.Unmarshal([]byte(`{"structure":{"public.t":"x"},"endpoints":{"0":["s1:1","s2:1"]}}`), &old); err != nil || old.Primaries != nil || len(old.Endpoints["0"]) != 2 {
		t.Fatalf("an older baseline: %v %+v", err, old)
	}
	if raw, _ := json.Marshal(old); strings.Contains(string(raw), "primaries") {
		t.Errorf("an older baseline gained primaries: %s", raw)
	}
}

// F1: the endpoints that the prepare really made the subscriptions with are what the hint compares. Started with standbys A and B, prepared with only A; when B is back
// the hint is raised. Without the record (the baseline of the start, A and B) the same reading raised nothing.
func TestAStandbyThatComesBackAfterAPrepareWithoutItRaisesTheHint(t *testing.T) {
	now := liveBaseline{Endpoints: map[string][]string{"0": {"p:1", "sa:1", "sb:1"}}}
	atStart := liveBaseline{Endpoints: map[string][]string{"0": {"p:1", "sa:1", "sb:1"}}}
	if atStart.endpointsStale(now) {
		t.Fatal("the baseline of the start and the cluster of now are the same")
	}
	// the prepare ran while sb was down: the recorder stores the endpoints of the subscription of the group
	recorded := atStart
	recorded.Endpoints = map[string][]string{"0": endpointStrings(livetransfer.GroupPlan{Group: 0, Endpoints: []livetransfer.Endpoint{{Host: "p", Port: 1}, {Host: "sa", Port: 1}}})}
	if !recorded.endpointsStale(now) {
		t.Fatal("sb is back and the subscription does not list it: no hint")
	}
	// through the readers, with the baseline that the record holds
	r := &liveReaders{baselines: &baselineReader{
		read: func(context.Context, int64) (string, *livePin, *liveBaseline, error) {
			return "app", &livePin{}, &recorded, nil
		},
		world: &countingWorld{base: now}, ttl: time.Hour}}
	if stale, err := r.HintStale(context.Background(), 1); err != nil || !stale {
		t.Fatalf("the hint: %v %v", stale, err)
	}
}
