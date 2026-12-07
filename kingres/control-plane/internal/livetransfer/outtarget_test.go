// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func goodSub() SubscriptionSpec {
	return SubscriptionSpec{
		Identity: testIdent, Group: 1,
		Endpoints: []Endpoint{{"10.0.0.1", 5432}, {"10.0.0.2", 6432}, {"db.example", 6433}},
		Database:  "app", Role: "kingres_xfer_7", Password: "p'w\\ d", RootCert: "system",
		Major: 18,
	}
}

func TestSubscriptionConnInfoParsesBackExactly(t *testing.T) {
	ci, err := SubscriptionConnInfo(goodSub())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(ci)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "10.0.0.1" || cfg.Port != 5432 || cfg.Database != "app" || cfg.User != "kingres_xfer_7" || cfg.Password != "p'w\\ d" {
		t.Fatalf("%q %d %q %q %q", cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password)
	}
	if len(cfg.Fallbacks) != 2 || cfg.Fallbacks[0].Host != "10.0.0.2" || cfg.Fallbacks[0].Port != 6432 || cfg.Fallbacks[1].Host != "db.example" || cfg.Fallbacks[1].Port != 6433 {
		t.Fatalf("fallbacks %+v", cfg.Fallbacks)
	}
	if cfg.TLSConfig == nil || cfg.TLSConfig.InsecureSkipVerify {
		t.Error("the subscription string does not verify the server")
	}
	for _, want := range []string{"sslmode='verify-full'", "target_session_attrs='primary'"} {
		if !strings.Contains(ci, want) {
			t.Errorf("%s missing from %s", want, ci)
		}
	}
}

func TestSubscriptionConnInfoRefusals(t *testing.T) {
	for name, mut := range map[string]func(*SubscriptionSpec){
		"no address":       func(s *SubscriptionSpec) { s.Endpoints = nil },
		"no password":      func(s *SubscriptionSpec) { s.Password = "" },
		"no root":          func(s *SubscriptionSpec) { s.RootCert = "" },
		"comma in host":    func(s *SubscriptionSpec) { s.Endpoints = []Endpoint{{"a,b", 1}} },
		"space in host":    func(s *SubscriptionSpec) { s.Endpoints = []Endpoint{{"a b", 1}} },
		"port zero":        func(s *SubscriptionSpec) { s.Endpoints = []Endpoint{{"a", 0}} },
		"port too large":   func(s *SubscriptionSpec) { s.Endpoints = []Endpoint{{"a", 70000}} },
		"nul in the value": func(s *SubscriptionSpec) { s.Database = "a\x00b" },
	} {
		s := goodSub()
		mut(&s)
		if _, err := SubscriptionConnInfo(s); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestCreateSubscription(t *testing.T) {
	st, err := CreateSubscription(goodSub())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(st.SQL, `CREATE SUBSCRIPTION "kingres_xfer_7_a1b2c3d4_g1" CONNECTION E'`) || !strings.Contains(st.SQL, `PUBLICATION "kingres_xfer_7" WITH (`) {
		t.Fatalf("%s", st.SQL)
	}
	for _, want := range []string{"create_slot = false", "slot_name = 'kingres_xfer_7_g1'", "copy_data = true", "connect = true", "enabled = true", "streaming = 'parallel'"} {
		if !strings.Contains(st.SQL, want) {
			t.Errorf("%q missing", want)
		}
	}
	if strings.Contains(st.SQL, "failover") {
		t.Error("failover asked without the setting")
	}
	if st.Args != nil {
		t.Error("a DDL statement with parameters")
	}
}

func TestCreateSubscriptionByVersion(t *testing.T) {
	s := goodSub()
	s.Failover = true
	if st, err := CreateSubscription(s); err != nil || !strings.Contains(st.SQL, "failover = true") {
		t.Fatalf("%v %v", st.SQL, err)
	}
	s.Major = 16
	if _, err := CreateSubscription(s); err == nil {
		t.Error("failover on 16 accepted")
	}
	for _, m := range []int{15, 20, 0} {
		s := goodSub()
		s.Major = m
		if _, err := CreateSubscription(s); err == nil {
			t.Errorf("major %d accepted", m)
		}
	}
	s = goodSub()
	s.Identity.NameHex = "xx"
	if _, err := CreateSubscription(s); err == nil {
		t.Error("a bad identity accepted")
	}
}

func TestSessionHardeningOnlyForSuperuser(t *testing.T) {
	if SessionHardening(false) != nil {
		t.Error("statements for a login that cannot run them")
	}
	h := SessionHardening(true)
	want := []string{"SET log_statement = 'none'", "SET log_min_duration_statement = -1", "SET log_min_error_statement = 'panic'", "SET track_activities = off",
		"SET log_parameter_max_length_on_error = 0", "SET pg_stat_statements.track = 'none'", "SET log_transaction_sample_rate = 0", "SET log_min_duration_sample = -1"}
	if len(h) != len(want) {
		t.Fatalf("%+v", h)
	}
	for i, w := range want {
		if h[i].SQL != w {
			t.Errorf("statement %d is %q, want %q", i, h[i].SQL, w)
		}
	}
}

func TestTargetAbandonStatements(t *testing.T) {
	s, _ := StopSubscription(testIdent, 2)
	if s.SQL != `ALTER SUBSCRIPTION "kingres_xfer_7_a1b2c3d4_g2" DISABLE` {
		t.Error(s.SQL)
	}
	d, _ := DropSubscription(testIdent, 2)
	if len(d) != 2 || d[0].SQL != `ALTER SUBSCRIPTION "kingres_xfer_7_a1b2c3d4_g2" SET (slot_name = NONE)` || d[1].SQL != `DROP SUBSCRIPTION "kingres_xfer_7_a1b2c3d4_g2"` {
		t.Errorf("%+v", d)
	}
	o, _ := ReadSubscriptionOID(testIdent, 2)
	if !strings.Contains(o.SQL, "pg_subscription") || !reflect.DeepEqual(o.Args, []any{"kingres_xfer_7_a1b2c3d4_g2"}) {
		t.Errorf("%+v", o)
	}
	if !strings.Contains(o.SQL, "current_database()") {
		t.Error("a subscription of another database of the target can be read")
	}
	dt, _ := DropTable("public", `o"1`)
	if dt.SQL != `DROP TABLE "public"."o""1"` || strings.Contains(strings.ToUpper(dt.SQL), "CASCADE") {
		t.Error(dt.SQL)
	}
	sm, _ := SetMarker(testIdent, "public", "orders")
	if sm.SQL != `COMMENT ON TABLE "public"."orders" IS 'kingres-transfer:c-9f3.example:7:a1b2c3d4'` {
		t.Error(sm.SQL)
	}
	rm, _ := ReadMarker("public", "orders")
	if rm.SQL != "SELECT obj_description($1::regclass, 'pg_class')" || rm.Args[0] != `"public"."orders"` {
		t.Errorf("%+v", rm)
	}
	if _, err := StopSubscription(Identity{}, 0); err == nil {
		t.Error("an empty identity accepted")
	}
}

func TestLSN(t *testing.T) {
	l, err := ParseLSN("16/B374D848")
	if err != nil || l != 0x16B374D848 || l.String() != "16/B374D848" {
		t.Fatalf("%v %v", l, err)
	}
	for _, bad := range []string{"", "0", "/1", "1/", "G/1", "123456789/1", "1/123456789", "1/2/3", "-1/0"} {
		if _, err := ParseLSN(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if l, _ := ParseLSN("0/0"); l != 0 {
		t.Error("0/0")
	}
}

func TestLevelAtCut(t *testing.T) {
	cuts := map[int]LSN{0: 100, 1: 200}
	slots := []SlotState{{0, 100, true}, {1, 250, true}}
	exp := map[int][]string{0: {"public.a", "public.b"}, 1: {"public.a"}}
	ready := []TableState{{0, "public", "a", 'r'}, {0, "public", "b", 'r'}, {1, "public", "a", 'r'}}
	if r := LevelAtCut(cuts, slots, exp, ready); !r.Level || len(r.Reasons) != 0 {
		t.Fatalf("%+v", r)
	}
	// the position passed the cut while a table is still being copied: not level
	copying := append([]TableState(nil), ready...)
	copying[1].State = 'd'
	r := LevelAtCut(cuts, slots, exp, copying)
	if r.Level || !reflect.DeepEqual(r.Reasons, []string{"table_not_ready:group 0:public.b"}) {
		t.Fatalf("%+v", r)
	}
	// behind, and a missing slot
	r = LevelAtCut(cuts, []SlotState{{0, 99, true}, {1, 0, false}}, exp, ready)
	if r.Level || !reflect.DeepEqual(r.Reasons, []string{"behind:group 0", "slot_missing:group 1"}) {
		t.Fatalf("%+v", r)
	}
	// a table the target never listed
	if r := LevelAtCut(cuts, slots, exp, ready[:2]); r.Level {
		t.Fatal("a missing table is level")
	}
	// no cut is never level
	if r := LevelAtCut(nil, nil, nil, nil); r.Level {
		t.Fatal("no cut is level")
	}
}

func TestRetention(t *testing.T) {
	if RetainedWAL(100, 40) != 60 || RetainedWAL(40, 100) != 0 || RetainedWAL(1<<63, 0) != 1<<62 {
		t.Error("RetainedWAL")
	}
	for _, c := range []struct {
		r, max int64
		want   Cap
	}{{0, 100, CapOK}, {49, 100, CapOK}, {50, 100, CapWarn}, {99, 100, CapWarn}, {100, 100, CapStop}, {5, 0, CapStop}} {
		if got := CheckRetention(c.r, c.max); got != c.want {
			t.Errorf("%d of %d: %s", c.r, c.max, got)
		}
	}
}
