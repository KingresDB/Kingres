// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

type feedWorld struct {
	c          liveCluster
	noIdentity map[string]bool
	sup        livetransfer.Support
}

func (w feedWorld) Cluster(context.Context, string) (liveCluster, error) { return w.c, nil }

type feedTarget struct {
	*fakeTarget
	have  map[string]bool // schema.name that exist on the target
	empty map[string]string
}

func (t feedTarget) Exists(_ context.Context, kind, name string) (bool, string, error) {
	if kind != livetransfer.KindTable {
		return t.have[kind+" "+name], "", nil
	}
	return t.have[name], "", nil
}
func (t feedTarget) QueryText(ctx context.Context, st livetransfer.Stmt) (string, error) {
	for k, v := range t.empty {
		if contains(st.SQL, k) {
			return v, nil
		}
	}
	return t.fakeTarget.QueryText(ctx, st)
}

func contains(s, sub string) bool {
	return len(sub) > 0 && len(s) >= len(sub) && (indexOf(s, sub) >= 0)
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func newTestFeed(g *fakeGroups, tgt liveTargetCloser, probe transferconn.ProbeResult) liveFeed {
	return liveFeed{
		world: feedWorld{c: liveCluster{
			Tables:   []livetransfer.Table{{Schema: "public", Name: "orders", Kind: livetransfer.KindHash}},
			Groups:   []livetransfer.GroupPlan{{Group: 0, Major: 18}, {Group: 1, Major: 18}},
			MapGroup: 0, Publishing: []int{0, 1},
		}},
		conns: &fakeUse{},
		dial:  g.dial,
		settings: func(context.Context) (api.LiveTransferSettings, error) {
			return api.LiveTransferSettings{ConnectTimeoutSeconds: 5, MaxRetainedWalBytes: 1 << 30, WalFreeMinPercent: 15}, nil
		},
		target: func(transferconn.Connection, transferconn.Secrets, time.Duration) liveTargetCloser { return tgt },
		probe: func(context.Context, transferconn.Connection, transferconn.Secrets, time.Duration) transferconn.ProbeResult {
			return probe
		},
		container: func() bool { return false },
		rebalance: func(context.Context) (bool, error) { return false, nil },
	}
}

func goodGroups() *fakeGroups {
	return &fakeGroups{byQuery: map[string][][]string{
		"wal_level":           {{"logical", "10", "1", "10", "2", "0"}},
		"pg_partition_tree":   {{"public", "orders_b1", "d", "true", "false"}},
		"pg_encoding_to_char": {{"UTF8"}},
	}}
}

func goodTgt() feedTarget {
	t := goodTarget()
	t.answers["pg_encoding_to_char"] = "UTF8"
	return feedTarget{fakeTarget: t, have: map[string]bool{}}
}

var okProbe = transferconn.ProbeResult{Code: transferconn.CodeOK, Version: 180003, Superuser: true}

func TestFeedBuildsTheInputFromTheClusterAndTheTarget(t *testing.T) {
	f := newTestFeed(goodGroups(), goodTgt(), okProbe)
	in, err := f.Input(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Groups) != 2 || in.Groups[0].WALLevel != "logical" || in.Groups[0].MaxSlots != 10 || in.Groups[0].UsedSlots != 1 || in.Groups[0].UsedWALSenders != 2 {
		t.Fatalf("groups %+v", in.Groups)
	}
	if len(in.Leaves) != 2 || in.Leaves[0].Root != "public.orders" || in.Leaves[0].Identity != 'd' || !in.Leaves[0].HasPrimary {
		t.Fatalf("leaves %+v", in.Leaves)
	}
	if in.Target.Major != 18 || !in.Target.EncodingMatch || in.Target.SyncWorkers != 3 || !in.Target.Superuser || len(in.Target.Existing) != 0 {
		t.Fatalf("target %+v", in.Target)
	}
	if in.MaxRetainedWALBytes != 1<<30 || in.WALFreeMinPercent != 15 {
		t.Fatalf("settings %+v", in)
	}
	rep, err := f.Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4, Acknowledge: []string{livetransfer.ItemTrustedTarget, livetransfer.ItemTransferRoleAnyAddress}})
	if err != nil || !rep.CanStart {
		t.Fatalf("%v %+v", err, rep.Items)
	}
}

func TestFeedLeafWithoutAKeyIsABlockerAndANonSuperuserIsAsked(t *testing.T) {
	g := goodGroups()
	g.byQuery["pg_partition_tree"] = [][]string{{"public", "orders_b1", "d", "false", "false"}}
	p := okProbe
	p.Superuser, p.Logging = false, []string{"log_statement=all"}
	f := newTestFeed(g, goodTgt(), p)
	rep, err := f.Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4, Acknowledge: []string{livetransfer.ItemTrustedTarget}})
	if err != nil || rep.CanStart {
		t.Fatalf("%v %+v", err, rep)
	}
	seen := map[string]bool{}
	for _, it := range rep.Items {
		seen[it.ID] = true
	}
	if !seen[livetransfer.ItemReplicaIdentity] || !seen[livetransfer.ItemTargetMayLogSecret] {
		t.Fatalf("items %+v", rep.Items)
	}
}

func TestFeedExistingTablesEncodingAndVersion(t *testing.T) {
	tgt := goodTgt()
	tgt.have[`"public"."orders"`] = true
	tgt.empty = map[string]string{"NOT EXISTS": "false"}
	tgt.answers["pg_encoding_to_char"] = "LATIN1"
	f := newTestFeed(goodGroups(), tgt, okProbe)
	in, err := f.Input(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Target.Existing) != 1 || in.Target.Existing[0].Empty || in.Target.EncodingMatch {
		t.Fatalf("target %+v", in.Target)
	}
	old := okProbe
	old.Code, old.Version = transferconn.CodeVersionUnsupported, 150004
	rep, err := newTestFeed(goodGroups(), goodTgt(), old).Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4})
	if err != nil || rep.CanStart {
		t.Fatalf("%v %+v", err, rep)
	}
	found := false
	for _, it := range rep.Items {
		found = found || (it.ID == livetransfer.ItemTargetVersion && it.Severity == livetransfer.Blocker)
	}
	if !found {
		t.Fatalf("a target of 15 is not a blocker: %+v", rep.Items)
	}
}

func TestFeedAProbeThatFailsIsNotAReportAndAStaleDigestIsRefused(t *testing.T) {
	bad := transferconn.ProbeResult{Code: transferconn.CodeAuthFailed}
	_, err := newTestFeed(goodGroups(), goodTgt(), bad).Input(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4})
	var nr *ErrTargetNotReady
	if !errors.As(err, &nr) || nr.Code != transferconn.CodeAuthFailed {
		t.Fatalf("err %v", err)
	}
	f := newTestFeed(goodGroups(), goodTgt(), okProbe)
	_, err = f.Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4, Digest: "not the digest"})
	if !errors.Is(err, livetransfer.ErrStale) {
		t.Fatalf("err %v", err)
	}
}

func TestFeedAGroupThatIsDownIsAnError(t *testing.T) {
	g := goodGroups()
	g.down = map[int]bool{1: true}
	if _, err := newTestFeed(g, goodTgt(), okProbe).Input(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4}); err == nil {
		t.Fatal("a missing group gave an input")
	}
	if g.open != 0 {
		t.Fatal("a session was left open")
	}
}

func (w feedWorld) Support(context.Context, string, []livetransfer.Table, map[string]bool) (livetransfer.Support, error) {
	return w.sup, nil
}
func (w feedWorld) Carried(_ context.Context, _ string, tables []livetransfer.Table) (map[string]bool, error) {
	out := map[string]bool{}
	for _, t := range tables {
		out[t.Schema+"."+t.Name] = w.noIdentity[t.Schema+"."+t.Name] == false
	}
	return out, nil
}

func TestFeedRefusesATableWhoseStructureHasNoIdentityOnTheTarget(t *testing.T) {
	f := newTestFeed(goodGroups(), goodTgt(), okProbe)
	f.world = feedWorld{c: f.world.(feedWorld).c, sup: f.world.(feedWorld).sup, noIdentity: map[string]bool{"public.orders": true}}
	rep, err := f.Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4, Acknowledge: []string{livetransfer.ItemTrustedTarget}})
	if err != nil || rep.CanStart {
		t.Fatalf("a table without an identity on the target was accepted: %v %+v", err, rep.Items)
	}
}

// A table that needs a sequence, a type of the database or an extension's operator class is a blocker, by name and reason, because the structure of a push carries
// none of them and the prepare would fail for ever (reviews N1, N13).
func TestFeedATableThatNeedsWhatAPushDoesNotCarryIsABlocker(t *testing.T) {
	g := goodGroups()
	g.byQuery["kingres_depends"] = [][]string{{"column mood has the type public.mood", "false"}, {"index t_idx uses the operator class gin_trgm_ops", "false"}}
	f := newTestFeed(g, goodTgt(), okProbe)
	rep, err := f.Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4, Acknowledge: []string{livetransfer.ItemTrustedTarget}})
	if err != nil || rep.CanStart {
		t.Fatalf("%v %+v", err, rep)
	}
	n := 0
	for _, it := range rep.Items {
		if it.ID == livetransfer.ItemDependencyNotCarried && it.Severity == livetransfer.Blocker && it.Subject == "public.orders" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d blockers: %+v", n, rep.Items)
	}
	// a sequence and an identity column are carried: not a blocker, a note that says where the values are set (design section 27.16)
	g = goodGroups()
	g.byQuery["kingres_depends"] = [][]string{{"column id takes its default from a sequence", "true"}, {"column n is an identity column", "true"}}
	f = newTestFeed(g, goodTgt(), okProbe)
	rep, err = f.Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4, Acknowledge: []string{livetransfer.ItemTrustedTarget, livetransfer.ItemTransferRoleAnyAddress}})
	if err != nil || !rep.CanStart {
		t.Fatalf("a sequence blocked the start: %v %+v", err, rep.Items)
	}
	found := false
	for _, it := range rep.Items {
		if it.ID == livetransfer.ItemSequenceValues && it.Severity == livetransfer.Note && strings.Contains(it.Subject, "public.orders") && strings.Contains(it.Detail, "stop the application") {
			found = true
		}
		if it.ID == livetransfer.ItemDependencyNotCarried {
			t.Errorf("a carried sequence is reported as a blocker: %+v", it)
		}
	}
	if !found {
		t.Errorf("no note says where the values of the sequences are set: %+v", rep.Items)
	}
	// and a table that needs nothing is not blocked
	f = newTestFeed(goodGroups(), goodTgt(), okProbe)
	if rep, err = f.Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4, Acknowledge: []string{livetransfer.ItemTrustedTarget, livetransfer.ItemTransferRoleAnyAddress}}); err != nil || !rep.CanStart {
		t.Errorf("%v %+v", err, rep)
	}
}

// F5: a support object that the push would make and that is on the target, and one that an adopted table needs and that is not, are blockers before anything is made.
func TestFeedChecksTheSupportObjectsAgainstTheTarget(t *testing.T) {
	f := newTestFeed(goodGroups(), feedTarget{fakeTarget: goodTgt().fakeTarget, have: map[string]bool{"sequence public.s": true}}, okProbe)
	f.world = feedWorld{c: f.world.(feedWorld).c, sup: livetransfer.Support{
		Objects: []livetransfer.SupportObject{{Kind: livetransfer.KindSequence, Name: "public.s"}, {Kind: livetransfer.KindType, Name: "app.free"}},
		Needed:  []livetransfer.SupportRef{{Kind: livetransfer.KindDomain, Name: "app.d"}},
	}}
	rep, err := f.Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4, Acknowledge: []string{livetransfer.ItemTrustedTarget}})
	if err != nil || rep.CanStart {
		t.Fatalf("%v %+v", err, rep.Items)
	}
	got := map[string]string{}
	for _, it := range rep.Items {
		if it.ID == livetransfer.ItemTargetObjectExists || it.ID == livetransfer.ItemTargetObjectMissing {
			got[it.ID] += it.Subject + ";"
		}
	}
	if got[livetransfer.ItemTargetObjectExists] != "sequence public.s;" || got[livetransfer.ItemTargetObjectMissing] != "domain app.d;" {
		t.Errorf("%v", got)
	}
}

// F13: nextval of a text name has no dependency in the catalogue, so its sequence cannot be found; the query marks it not carried and the report blocks.
func TestTheDependencyQueryDoesNotCarryANextvalOfText(t *testing.T) {
	for _, want := range []string{"pg_catalog.pg_depend dd", "nextval of text", "pg_attrdef", "relkind = 'S'"} {
		if !strings.Contains(dependsSQL, want) {
			t.Errorf("dependsSQL lacks %q", want)
		}
	}
	g := goodGroups()
	g.byQuery["kingres_depends"] = [][]string{{"column id calls nextval on a name that the catalogue does not follow (nextval of text)", "false"}}
	rep, err := newTestFeed(g, goodTgt(), okProbe).Report(context.Background(), livetransfer.StartRequest{Database: "app", ConnectionID: 4, Acknowledge: []string{livetransfer.ItemTrustedTarget}})
	if err != nil || rep.CanStart {
		t.Fatalf("%v %+v", err, rep.Items)
	}
}
