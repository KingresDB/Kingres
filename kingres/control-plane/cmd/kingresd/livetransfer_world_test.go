// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

func member(server string, port int, state string) api.ReplicationMember {
	return api.ReplicationMember{ServerID: server, Port: port, State: state}
}

func testTopology(groups ...api.ShardGroup) func(context.Context) (api.ReplicationTopology, error) {
	return func(context.Context) (api.ReplicationTopology, error) {
		return api.ReplicationTopology{Groups: groups}, nil
	}
}

func tbl(schema, name, method string) api.Table {
	t := api.Table{Schema: schema, Name: name, Classes: []string{"plain"}}
	if method != "" {
		t.Distribution = &api.TableDistribution{Method: method}
	}
	return t
}

func testPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a real certificate but bytes")})
}

var _ = x509.ParseCertificate

func newTestWorld(tables []api.Table, groups ...api.ShardGroup) clusterWorld {
	g := &fakeGroups{}
	return clusterWorld{
		tables:   func(context.Context, string) ([]api.Table, error) { return tables, nil },
		topology: testTopology(groups...),
		major:    func(context.Context, int, string) (int, error) { return 180007, nil },
		structure: func(context.Context, string) (string, string, error) {
			return "CREATE TABLE public.orders (id int NOT NULL);\nCREATE TABLE public.countries (c int NOT NULL);", "ALTER TABLE ONLY public.orders ADD CONSTRAINT o PRIMARY KEY (id);\nALTER TABLE ONLY public.countries ADD CONSTRAINT c PRIMARY KEY (c);", nil
		},
		rootPEM: func() ([]byte, error) { return testPEM(), nil },
		dial:    g.dial,
		oids:    func(context.Context, int64) ([]uint32, error) { return nil, nil },
	}
}

func twoGroups() []api.ShardGroup {
	p0, p1 := member("s1", 5432, "running"), member("s2", 5432, "running")
	return []api.ShardGroup{
		{ID: 0, IsMapGroup: true, Primary: &p0, Standbys: []api.ReplicationMember{member("s2", 6432, "running"), member("s3", 6433, "stopped")}},
		{ID: 1, Primary: &p1, Standbys: []api.ReplicationMember{member("s1", 6432, "running")}},
	}
}

func TestWorldPlanPlacesTablesAndAddressesEveryRunningInstance(t *testing.T) {
	w := newTestWorld([]api.Table{tbl("public", "orders", "hash"), tbl("public", "countries", "reference")}, twoGroups()...)
	plan, err := w.Plan(context.Background(), liveRecord{ID: 5, Database: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.MapGroup != 0 || len(plan.Groups) != 2 || plan.Groups[0].Major != 18 {
		t.Fatalf("plan: %+v", plan)
	}
	var eps []string
	for _, e := range plan.Groups[0].Endpoints {
		eps = append(eps, e.Host+":"+itoa(e.Port))
	}
	if strings.Join(eps, ",") != "s1:5432,s2:6432" {
		t.Fatalf("a stopped standby must not be addressed: %v", eps)
	}
	if strings.Join(plan.RoleHosts, ",") != "g0,g1" {
		t.Fatalf("hosts %v", plan.RoleHosts)
	}
	if plan.RootCert != "system" || len(plan.ClusterRoot) != 64 || plan.Structure == nil || plan.Source == nil {
		t.Fatalf("plan: %+v", plan)
	}
	if kinds := []livetransfer.TableKind{plan.Tables[0].Kind, plan.Tables[1].Kind}; kinds[0] != livetransfer.KindHash || kinds[1] != livetransfer.KindReference {
		t.Fatalf("kinds %v", kinds)
	}
	src := plan.Source.(*clusterSource)
	if len(src.publishing) != 2 || src.mapGroup != 0 {
		t.Fatalf("source: %+v", src)
	}
}

func TestWorldRootCertificateOptionIsCarried(t *testing.T) {
	w := newTestWorld([]api.Table{tbl("public", "orders", "hash"), tbl("public", "countries", "reference")}, twoGroups()...)
	plan, err := w.Plan(context.Background(), liveRecord{ID: 5, Database: "app", RootCert: "/etc/ssl/kingres-root.crt"})
	if err != nil || plan.RootCert != "/etc/ssl/kingres-root.crt" {
		t.Fatalf("%v %+v", err, plan.RootCert)
	}
}

func TestWorldRefusesWhatItCannotPlaceWithoutGuessing(t *testing.T) {
	cases := map[string][]api.Table{
		"plain table on several groups": {tbl("public", "t", "")},
		"schema distribution":           {tbl("public", "t", "schema")},
	}
	for name, ts := range cases {
		w := newTestWorld(ts, twoGroups()...)
		if _, err := w.Plan(context.Background(), liveRecord{ID: 5, Database: "app"}); err == nil {
			t.Errorf("%s: a plan was made", name)
		}
	}
	// a group without a primary
	gs := twoGroups()
	gs[1].Primary = nil
	w := newTestWorld([]api.Table{tbl("public", "orders", "hash")}, gs...)
	if _, err := w.Plan(context.Background(), liveRecord{ID: 5, Database: "app"}); err == nil {
		t.Error("a cluster with a group without a primary was planned")
	}
	// no table at all
	w = newTestWorld(nil, twoGroups()...)
	if _, err := w.Plan(context.Background(), liveRecord{ID: 5, Database: "app"}); err == nil {
		t.Error("an empty database was planned")
	}
	// a table whose structure is not in the dump
	w = newTestWorld([]api.Table{tbl("public", "orders", "hash"), tbl("public", "missing", "reference")}, twoGroups()...)
	plan, err := w.Plan(context.Background(), liveRecord{ID: 5, Database: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Structure(livetransfer.Table{Schema: "public", Name: "missing"}); err == nil {
		t.Error("an empty structure was given")
	}
}

func TestWorldSinglePlainTableOnOneGroup(t *testing.T) {
	p := member("s1", 5432, "running")
	w := newTestWorld([]api.Table{tbl("public", "orders", "")}, api.ShardGroup{ID: 0, IsMapGroup: true, Primary: &p})
	c, err := w.Cluster(context.Background(), "app")
	if err != nil || c.Tables[0].Kind != livetransfer.KindLocal || c.Tables[0].Group != 0 || len(c.Publishing) != 1 {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestWorldReportsLedgerAndColumnar(t *testing.T) {
	am := "columnar"
	a, b := tbl("public", "orders", "hash"), tbl("public", "countries", "reference")
	a.Classes = []string{"distributed", "ledger"}
	b.Storage = &api.TableStorage{AccessMethod: &am}
	w := newTestWorld([]api.Table{a, b}, twoGroups()...)
	c, err := w.Cluster(context.Background(), "app")
	if err != nil || len(c.Ledger) != 1 || c.Ledger[0] != "public.orders" || len(c.Columnar) != 1 || c.Columnar[0] != "public.countries" {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestAllTablesFollowsEveryPage(t *testing.T) {
	next := "c1"
	pages := map[string]api.TablePage{"": {Items: []api.Table{tbl("a", "x", "")}, NextCursor: &next}, "c1": {Items: []api.Table{tbl("a", "y", "")}}}
	got, err := allTables(func(_ context.Context, _, cursor string) (api.TablePage, error) { return pages[cursor], nil })(context.Background(), "d")
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", err, got)
	}
}

// The set of instances of a group changes (a standby restarts, a server is added); the hosts of the binding of the role's secret must not (review M5).
func TestWorldRoleHostsDoNotFollowTheStandbys(t *testing.T) {
	a := newTestWorld([]api.Table{tbl("public", "orders", "hash")}, twoGroups()...)
	gs := twoGroups()
	gs[0].Standbys = append(gs[0].Standbys, member("s9", 6440, "running"))
	gs[1].Standbys = nil
	b := newTestWorld([]api.Table{tbl("public", "orders", "hash")}, gs...)
	pa, err := a.Plan(context.Background(), liveRecord{ID: 5, Database: "app"})
	if err != nil {
		t.Fatal(err)
	}
	pb, err := b.Plan(context.Background(), liveRecord{ID: 5, Database: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(pa.RoleHosts, ",") != strings.Join(pb.RoleHosts, ",") {
		t.Fatalf("the binding changed with the standbys: %v %v", pa.RoleHosts, pb.RoleHosts)
	}
	if len(pb.Groups[0].Endpoints) != 3 {
		t.Fatalf("the subscription must still list every running instance: %+v", pb.Groups[0].Endpoints)
	}
}

// A transfer opens from what it fixed at the start: a table that is made later, one that cannot be placed, and a group that is added are not part of it, and the
// dump is not read until a step asks for the structure (review H2).
func TestWorldOpensFromThePinAndReadsNoStructureUntilAsked(t *testing.T) {
	w := newTestWorld([]api.Table{tbl("public", "orders", "hash")}, twoGroups()...)
	c, err := w.Cluster(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	pin := c.Pin()
	// later: a table that a push cannot place, and a third group
	later := []api.Table{tbl("public", "orders", "hash"), tbl("public", "newer", "range")}
	reads := 0
	w2 := newTestWorld(later, append(twoGroups(), api.ShardGroup{ID: 2, Primary: func() *api.ReplicationMember { m := member("s4", 5432, "running"); return &m }()})...)
	inner := w2.structure
	w2.structure = func(ctx context.Context, db string) (string, string, error) { reads++; return inner(ctx, db) }
	if _, err := w2.Plan(context.Background(), liveRecord{ID: 5, Database: "app"}); err == nil {
		t.Fatal("without a pin the later table must be refused")
	}
	plan, err := w2.Plan(context.Background(), liveRecord{ID: 5, Database: "app", Pin: &pin})
	if err != nil {
		t.Fatalf("an abandon or a rotation was blocked by a table made later: %v", err)
	}
	if len(plan.Tables) != 1 || len(plan.Groups) != 2 {
		t.Fatalf("the pin was not kept: %+v", plan)
	}
	if reads != 0 {
		t.Fatalf("the dump was read %d times by a plan that no step asked the structure of", reads)
	}
	if _, err := plan.Structure(plan.Tables[0]); err != nil || reads != 1 {
		t.Fatalf("%v reads %d", err, reads)
	}
	if _, err := plan.Structure(plan.Tables[0]); err != nil || reads != 1 {
		t.Fatalf("the dump is read once per plan: %v reads %d", err, reads)
	}
}

func TestWorldRefusesNoMapGroupAndDottedNames(t *testing.T) {
	gs := twoGroups()
	gs[0].IsMapGroup = false
	if _, err := newTestWorld([]api.Table{tbl("public", "orders", "hash")}, gs...).Cluster(context.Background(), "app"); err == nil {
		t.Error("a cluster with no map group was accepted (review L4)")
	}
	if _, err := newTestWorld([]api.Table{tbl("a.b", "c", "hash")}, twoGroups()...).Cluster(context.Background(), "app"); err == nil {
		t.Error("a table whose schema has a dot was accepted (review L7)")
	}
}
