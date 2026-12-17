// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdckeeper

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

func kinds(cs []Condition) string {
	var s []string
	for _, c := range cs {
		s = append(s, c.Kind+"|"+c.Subject+"|"+c.Severity)
	}
	return strings.Join(s, ";")
}

func TestEvaluateAlerts(t *testing.T) {
	ref := []string{"app.refs"}
	got := EvaluateAlerts(Snapshot{LagWarnSeconds: 60, UnsealedServers: []string{"s2"}, Mirrors: []MirrorFacts{
		{ID: 1, Name: "m1", State: "broken", StateDetail: "position_lost: the source removed it", LagSeconds: -1},
		{ID: 2, Name: "m2", State: "streaming", LagSeconds: 700, Blocked: []BlockedTable{{"app", "t", "truncate_seen"}}, ReferenceTables: ref, Guard: []cdcguard.Finding{
			{Node: "n1", Table: "app.refs", Code: cdcguard.FOtherCanWrite, Detail: "bob:UPDATE"},
			{Node: "n1", Table: "app.t", Code: cdcguard.FTriggerMissing},
			{Node: "n2", Table: "app.t", Code: cdcguard.FTriggerMissing},
		}},
		{ID: 3, Name: "m3", State: "streaming", LagSeconds: 30, ReferenceTables: ref, Guard: []cdcguard.Finding{{Node: "n1", Code: cdcguard.FWriteAllDataMember, Detail: "ann"}}},
		{ID: 4, Name: "m4", State: "streaming", LagSeconds: 30, Guard: []cdcguard.Finding{{Node: "n1", Table: "app.x", Code: cdcguard.FOtherCanWrite, Detail: "bob:UPDATE"}}},
	}})
	want := "cdcBehind|mirror:2|critical;cdcBroken|mirror:1|critical;cdcReferenceWritable|mirror:2|table:app.refs|warning;cdcReferenceWritable|mirror:3|warning;" +
		"cdcRetentionLost|mirror:1|critical;cdcSecretUnsealed|server:s2|warning;cdcTableBlocked|mirror:2|table:app.t|warning;" +
		"mirrorGuardBroken|mirror:2|table:app.t|critical;mirrorGuardBroken|mirror:3|critical;mirrorGuardBroken|mirror:4|table:app.x|critical"
	if kinds(got) != want {
		t.Errorf("got\n%s\nwant\n%s", kinds(got), want)
	}
	// a reference table's write grant is the P25-16 alert and not a guard alert
	for _, c := range got {
		if c.Kind == AlertGuardBroken && c.Subject == "mirror:2|table:app.refs" {
			t.Error("a write grant on a reference table is not mirrorGuardBroken")
		}
	}
}

type sink struct {
	mu     sync.Mutex
	open   map[string]bool
	raised int
}

func (s *sink) Raise(_ context.Context, kind, _, subject, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open[kind+"|"+subject] = true
	s.raised++
	return nil
}
func (s *sink) Clear(_ context.Context, kind, subject string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, kind+"|"+subject)
	return nil
}
func (s *sink) Open(context.Context, []string) ([]OpenAlert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []OpenAlert
	for k := range s.open {
		i := strings.Index(k, "|")
		out = append(out, OpenAlert{k[:i], k[i+1:]})
	}
	return out, nil
}

type recs struct {
	m    []cdcstore.Mirror
	tabs map[int64][]cdcstore.TableRecord
}

func (r recs) ListMirrors(context.Context) ([]cdcstore.Mirror, error) { return r.m, nil }
func (r recs) ListTables(_ context.Context, id int64) ([]cdcstore.TableRecord, error) {
	return r.tabs[id], nil
}

type nodes struct {
	mu      sync.Mutex
	servers []string
	broken  bool
	fail    string
	// serversErr is the answer of Servers: a group without a primary is an error, not a shorter list
	serversErr error
	execs      map[string][]string
	routed     []string
}

func (n *nodes) Servers(context.Context, string) ([]string, error) {
	if n.serversErr != nil {
		return nil, n.serversErr
	}
	return n.servers, nil
}
func (n *nodes) Observe(_ context.Context, _, server string, id int64, tables []cdcguard.Table) (cdcguard.Obs, error) {
	if server == n.fail {
		return cdcguard.Obs{}, context.DeadlineExceeded
	}
	o := cdcguard.Obs{Node: server}
	for _, t := range tables {
		o.Tables = append(o.Tables, cdcguard.TableObs{Table: t, Exists: true})
	}
	return o, nil
}
func (n *nodes) Router(_ context.Context, _ string, s []string) error {
	n.routed = append(n.routed, s...)
	return nil
}
func (n *nodes) Exec(_ context.Context, _, server string, s []string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.execs == nil {
		n.execs = map[string][]string{}
	}
	n.execs[server] = append(n.execs[server], s...)
	return nil
}

func TestPassRepairsOnceAndKeepsAlertsOfUnreadMirrors(t *testing.T) {
	m := cdcstore.Mirror{ID: 7, Name: "m7", Database: "d", State: "streaming", CreatedBy: "alice"}
	r := recs{m: []cdcstore.Mirror{m}, tabs: map[int64][]cdcstore.TableRecord{7: {{TargetSchema: "app", TargetTable: "t", Kind: "distributed", State: "mirrored"}}}}
	n := &nodes{servers: []string{"s1", "s2"}}
	sk := &sink{open: map[string]bool{}}
	repairs, audits := 0, 0
	k := &Keeper{Records: r, Nodes: n, Sink: sk, ServiceRole: "kingres_service",
		Repair: func(context.Context, int64) error { repairs++; return nil }, AutoRepair: func(context.Context) bool { return true },
		Audit: func(_ context.Context, a string, _ map[string]any) { audits++; _ = a }}
	for i := 0; i < 3; i++ {
		if _, err := k.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	// the empty observation shows missing roles and so on on both servers: reported and repaired once, the alert stays open
	if repairs != 1 || audits != 1 {
		t.Errorf("repairs %d audits %d, want one each", repairs, audits)
	}
	if !sk.open["mirrorGuardBroken|mirror:7"] {
		t.Errorf("open: %v", sk.open)
	}
	// a server that cannot be read keeps the guard alerts and changes nothing
	n.fail = "s2"
	if res, err := k.Pass(context.Background()); err != nil || len(res.Unread) != 1 || !sk.open["mirrorGuardBroken|mirror:7"] {
		t.Errorf("unread pass: %+v %v %v", res, err, sk.open)
	}
	// the mirror leaves the guarded states: the alerts are closed
	r.m[0].State = "stopped"
	if _, err := k.Pass(context.Background()); err != nil || len(sk.open) != 0 {
		t.Errorf("after the stop: %v %v", err, sk.open)
	}
}

func TestEnsureServerMakesTheGuardOnlyOnTheNewServerForGuardedMirrors(t *testing.T) {
	g := cdcstore.Mirror{ID: 1, Name: "g", Database: "d", State: "streaming", CreatedBy: "alice"}
	draft := cdcstore.Mirror{ID: 2, Name: "x", Database: "d", State: "draft"}
	other := cdcstore.Mirror{ID: 3, Name: "o", Database: "e", State: "streaming"}
	tabs := []cdcstore.TableRecord{{TargetSchema: "app", TargetTable: "t", Kind: "distributed", State: "mirrored"}, {TargetSchema: "app", TargetTable: "refs", Kind: "reference", State: "mirrored"}}
	r := recs{m: []cdcstore.Mirror{g, draft, other}, tabs: map[int64][]cdcstore.TableRecord{1: tabs, 2: tabs, 3: tabs}}
	n := &nodes{servers: []string{"s1"}}
	k := &Keeper{Records: r, Nodes: n, ServiceRole: "kingres_service"}
	if err := k.EnsureServer(context.Background(), "d", "s9"); err != nil {
		t.Fatal(err)
	}
	if len(n.execs) != 1 || len(n.execs["s9"]) == 0 {
		t.Fatalf("execs: %v", n.execs)
	}
	joined := strings.Join(n.execs["s9"], "\n")
	for _, w := range []string{"kingres_mirror_1", "CREATE TRIGGER", "guard"} {
		if !strings.Contains(joined, w) {
			t.Errorf("the statements lack %q", w)
		}
	}
	if strings.Contains(joined, "kingres_mirror_2") || strings.Contains(joined, "kingres_mirror_3") {
		t.Error("a draft mirror or a mirror of another database got a guard")
	}
	if strings.Contains(joined, `"app"."refs" FOR EACH`) || strings.Contains(joined, "refs\" FOR EACH ROW") {
		t.Error("a reference table must not get a trigger")
	}
}

func TestRepairRunsRouterStepsOnceAndNodeStepsOnEveryServer(t *testing.T) {
	m := cdcstore.Mirror{ID: 1, Name: "g", Database: "d", State: "streaming", CreatedBy: "alice"}
	n := &nodes{servers: []string{"s1", "s2", "s3"}}
	tabs := TablesOf([]cdcstore.TableRecord{{TargetSchema: "app", TargetTable: "t", Kind: "distributed", State: "mirrored"}, {TargetSchema: "app", TargetTable: "gone", Kind: "local", State: "excluded"}})
	if len(tabs) != 1 {
		t.Fatalf("an excluded table has no guard: %v", tabs)
	}
	if err := Repair(context.Background(), n, m, "kingres_service", tabs); err != nil {
		t.Fatal(err)
	}
	if len(n.routed) == 0 || len(n.execs) != 3 {
		t.Fatalf("routed %d execs %d", len(n.routed), len(n.execs))
	}
}

// Review rev25mir H4 and L4: a structure change and a failing runner have alerts, and a pause that an administrator asked for has none.
func TestEvaluateAlertsStructureChangedAndRunnerFailing(t *testing.T) {
	got := EvaluateAlerts(Snapshot{Mirrors: []MirrorFacts{
		{ID: 1, Name: "a", State: "streaming", LagSeconds: -1, Blocked: []BlockedTable{{"app", "t", "structure_changed"}}},
		{ID: 2, Name: "b", State: "paused", StateDetail: "target_data_error 23505 duplicate key", LagSeconds: -1},
		{ID: 3, Name: "c", State: "paused", StateDetail: "operator", LagSeconds: -1},
		{ID: 4, Name: "d", State: "paused", StateDetail: "app.t truncate_seen", LagSeconds: -1},
	}})
	want := "cdcRunnerFailing|mirror:2|warning;cdcStructureChanged|mirror:1|table:app.t|warning;cdcTableBlocked|mirror:1|table:app.t|warning"
	if kinds(got) != want {
		t.Errorf("got\n%s\nwant\n%s", kinds(got), want)
	}
}

// Review rev25mir M3 and M1 (guardRepair): a repair that failed is tried again, one that worked is not repeated at once, and with guardRepair off nothing is repaired.
func TestRepairIsRetriedAfterAFailureAndOnlyWhenSwitchedOn(t *testing.T) {
	m := cdcstore.Mirror{ID: 7, Name: "m7", Database: "d", State: "streaming", CreatedBy: "alice"}
	r := recs{m: []cdcstore.Mirror{m}, tabs: map[int64][]cdcstore.TableRecord{7: {{TargetSchema: "app", TargetTable: "t", Kind: "distributed", State: "mirrored"}}}}
	n := &nodes{servers: []string{"s1"}}
	now := time.Now()
	repairs, failFirst := 0, 2
	on := false
	k := &Keeper{Records: r, Nodes: n, ServiceRole: "kingres_service", Now: func() time.Time { return now },
		AutoRepair: func(context.Context) bool { return on },
		Repair: func(context.Context, int64) error {
			repairs++
			if failFirst > 0 {
				failFirst--
				return errors.New("a node is down")
			}
			return nil
		}}
	pass := func(advance time.Duration) {
		now = now.Add(advance)
		if _, err := k.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	pass(0)
	if repairs != 0 {
		t.Fatal("guardRepair is off: the keeper only reports")
	}
	on = true
	pass(time.Second)
	pass(time.Second) // inside the pause after the failure
	if repairs != 1 {
		t.Fatalf("one try, then the pause: %d", repairs)
	}
	pass(20 * time.Second)
	pass(time.Minute)
	if repairs != 3 {
		t.Fatalf("a failed repair is tried again: %d", repairs)
	}
	pass(time.Minute) // started: not repeated at once
	if repairs != 3 {
		t.Fatalf("%d", repairs)
	}
	pass(6 * time.Minute) // started and the findings are still there: tried again
	if repairs != 4 {
		t.Fatalf("%d", repairs)
	}
}

func TestPassRaisesBehindFromTheSummaryCutoverBlockedAndPackageMissing(t *testing.T) {
	ctx := context.Background()
	r := recs{m: []cdcstore.Mirror{
		{ID: 1, Name: "m1", SourceID: 11, Database: "d", State: "streaming", Progress: []byte(`{"lagSeconds": 700, "position": "ab"}`)},
		{ID: 2, Name: "m2", SourceID: 11, Database: "d", State: "paused", Progress: []byte(`{"lagSeconds": 9000}`)}, // a paused mirror's old lag is not a lag
		{ID: 3, Name: "m3", SourceID: 12, Database: "d", State: "cutover"},
	}, tabs: map[int64][]cdcstore.TableRecord{}}
	sk := &sink{open: map[string]bool{}}
	k := &Keeper{Records: r, Nodes: &nodes{servers: []string{"s1"}}, Sink: sk, ServiceRole: "kingres_service",
		LagWarnSeconds: func(context.Context) (int, error) { return 60, nil },
		Cutover:        func(_ context.Context, id int64) string { return map[int64]string{3: "verification_failed"}[id] },
		Packages:       func(context.Context) []string { return []string{"s2"} },
		SourceKind:     func(_ context.Context, id int64) string { return map[int64]string{11: "mysql", 12: "postgres"}[id] }}
	if _, err := k.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"cdcBehind|mirror:1", "cdcCutoverBlocked|mirror:3", "cdcPackageMissing|server:s2"} {
		if !sk.open[want] {
			t.Errorf("%s is not open: %v", want, sk.open)
		}
	}
	if sk.open["cdcBehind|mirror:2"] {
		t.Error("the stale lag of a paused mirror raised cdcBehind")
	}
	// the package arrives: the alert closes
	k.Packages = func(context.Context) []string { return nil }
	if _, err := k.Pass(ctx); err != nil || sk.open["cdcPackageMissing|server:s2"] {
		t.Errorf("after the package: %v %v", err, sk.open)
	}
}

// 0.5.1 walkthrough F4: while the servers cannot be listed (a group has no primary), the pass reads nothing, repairs nothing and keeps the alerts as they were:
// it neither raises "the write guard is broken" nor ends one.
func TestAPassWhileAGroupHasNoPrimaryIsUnknownNotBroken(t *testing.T) {
	m := cdcstore.Mirror{ID: 7, Name: "m7", Database: "d", State: "streaming", CreatedBy: "alice"}
	r := recs{m: []cdcstore.Mirror{m}, tabs: map[int64][]cdcstore.TableRecord{7: {{TargetSchema: "sales", TargetTable: "clients", Kind: "local", State: "mirrored"}}}}
	n := &nodes{servers: []string{"s1"}, serversErr: errors.New("the group 2 has no primary now")}
	sk := &sink{open: map[string]bool{}}
	repairs := 0
	k := &Keeper{Records: r, Nodes: n, Sink: sk, ServiceRole: "kingres_service",
		Repair: func(context.Context, int64) error { repairs++; return nil }, AutoRepair: func(context.Context) bool { return true }}
	res, err := k.Pass(context.Background())
	if err != nil || len(res.Unread) != 1 || repairs != 0 || len(sk.open) != 0 || sk.raised != 0 {
		t.Fatalf("pass: %+v %v repairs %d open %v raised %d", res, err, repairs, sk.open, sk.raised)
	}
}
