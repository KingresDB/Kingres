// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"strings"
	"testing"
)

func inst(sys SystemID, name string, mod func(*InstanceSettings)) InstanceSettings {
	i := InstanceSettings{System: sys, Instance: name, Preload: []string{"pg_stat_statements", "kingres"}, ComputeQueryID: "on",
		TLSReplication: true, MaxConnections: 500, BenchDatabase: "bench", BenchRole: "postgres",
		Settings: map[string]string{"shared_buffers": "8GB", "work_mem": "64MB", "synchronous_commit": "on", "fsync": "on", "port": "5432"}}
	if mod != nil {
		mod(&i)
	}
	return i
}

var gateCommon = map[string]string{"shared_buffers": "8GB", "work_mem": "64MB", "synchronous_commit": "on", "fsync": "on"}

func TestGatePassesIdenticalInstances(t *testing.T) {
	g := Gate(gateCommon, []InstanceSettings{inst("S1", "a", nil), inst("S4", "b", nil)}, nil, 128)
	if err := g.Err(); err != nil || len(g.Diff) != 0 {
		t.Fatalf("%v %v", err, g.Diff)
	}
}

func TestGateStopsADeliberateDifference(t *testing.T) { // the test of H4
	bad := inst("S4", "b", func(i *InstanceSettings) { i.Settings["work_mem"] = "4MB" })
	g := Gate(gateCommon, []InstanceSettings{inst("S1", "a", nil), bad}, nil, 128)
	if g.Err() == nil || !strings.Contains(g.Err().Error(), "work_mem") {
		t.Fatalf("not refused: %v", g.Err())
	}
}

func TestGateAllowsAListedDifferenceOnlyWithAReason(t *testing.T) {
	bad := inst("S4", "b", func(i *InstanceSettings) { i.Settings["work_mem"] = "4MB" })
	g := Gate(gateCommon, []InstanceSettings{bad}, []GateAllow{{"work_mem", "managed by kingresd"}}, 1)
	if g.Err() != nil || len(g.Diff) != 1 || g.Diff[0].Reason == "" {
		t.Fatalf("%v %v", g.Err(), g.Diff)
	}
	g = Gate(gateCommon, []InstanceSettings{bad}, []GateAllow{{"work_mem", " "}}, 1)
	if g.Err() == nil {
		t.Fatal("an allowance without a reason must refuse")
	}
}

func TestGateReadsTheDurabilityOfARoleSetting(t *testing.T) {
	// pg_settings says on; the database is set to off (F5): only the role
	// setting shows it.
	bad := inst("S4", "b", func(i *InstanceSettings) {
		i.RoleSettings = []RoleSetting{{Database: "bench", Role: "postgres", Name: "synchronous_commit", Value: "off"}}
	})
	g := Gate(gateCommon, []InstanceSettings{bad}, nil, 1)
	if g.Err() == nil || !strings.Contains(g.Err().Error(), "synchronous_commit") {
		t.Fatalf("not refused: %v", g.Err())
	}
}

func TestGateComparesPreloadQueryIDTLSAndConnections(t *testing.T) {
	cases := map[string]func(*InstanceSettings){
		"preload":   func(i *InstanceSettings) { i.Preload = []string{"kingres"} },
		"query id":  func(i *InstanceSettings) { i.ComputeQueryID = "off" },
		"TLS":       func(i *InstanceSettings) { i.TLSReplication = false },
		"max conns": func(i *InstanceSettings) { i.MaxConnections = 100 },
	}
	for name, mod := range cases {
		g := Gate(gateCommon, []InstanceSettings{inst("S1", "a", nil), inst("S2", "b", mod)}, nil, 256)
		if g.Err() == nil {
			t.Errorf("%s: not refused", name)
		}
	}
}

func TestGateMissingSettingIsADifference(t *testing.T) {
	i := inst("S1", "a", func(i *InstanceSettings) { delete(i.Settings, "fsync") })
	if g := Gate(gateCommon, []InstanceSettings{i}, nil, 1); g.Err() == nil {
		t.Fatal("a setting that was not reported must not pass")
	}
}

func TestClientBound(t *testing.T) { // the test of H5: a busy loop on the client is marked
	idle := []ClientSample{{0.2, 0.5, 0.1}, {0.3, 0.6, 0.1}}
	if b, _ := ClientBound(idle); b {
		t.Fatal("an idle client is marked")
	}
	for name, s := range map[string][]ClientSample{
		"cpu":     {{0.9, 0.5, 0.1}, {0.8, 0.5, 0.1}},
		"thread":  {{0.3, 0.95, 0.1}},
		"network": {{0.3, 0.5, 0.6}},
		"none":    nil,
	} {
		if b, why := ClientBound(s); !b || why == "" {
			t.Errorf("%s: not marked (%q)", name, why)
		}
	}
	if b, _ := ClientBound([]ClientSample{{0.2, 0.5, 0.1}, {0.2, 0.5, 0.1}, {0.2, 0.5, 0.1}, {0.95, 0.5, 0.1}}); b {
		t.Fatal("one spike is not a bound")
	}
}

func TestCPUBusy(t *testing.T) {
	prev := "cpu  100 0 100 700 100 0 0 0 0 0"
	cur := "cpu  200 0 200 800 100 0 0 0 0 0" // 200 busy of 300 more ticks
	got, err := CPUBusy(prev, cur)
	if err != nil || got < 0.66 || got > 0.67 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := CPUBusy(prev, prev); err == nil {
		t.Fatal("a stalled counter must be an error")
	}
	if _, err := CPUBusy("cpu0 1 2 3 4 5", cur); err == nil {
		t.Fatal("a per-core line is not the aggregate")
	}
}

func TestParseCommonConf(t *testing.T) {
	m, err := ParseCommonConf("# c\nwork_mem = '64MB'  # trailing\nfsync=on\n\nsearch_path = '\"$user\", public'\n")
	if err != nil || m["work_mem"] != "64MB" || m["fsync"] != "on" || m["search_path"] != `"$user", public` || len(m) != 3 {
		t.Fatalf("%v %v", m, err)
	}
	for _, bad := range []string{"novalue\n", "= 3\n", "a = 1\na = 2\n"} {
		if _, err := ParseCommonConf(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestGateRoleSettingsApplyOnlyToTheBenchmarkSession(t *testing.T) {
	other := inst("S1", "a", func(i *InstanceSettings) {
		i.RoleSettings = []RoleSetting{{Database: "other", Role: "x", Name: "synchronous_commit", Value: "off"}}
	})
	if g := Gate(gateCommon, []InstanceSettings{other}, nil, 1); g.Err() != nil {
		t.Fatalf("a setting of another database refused the run: %v", g.Err())
	}
	mine := inst("S1", "a", func(i *InstanceSettings) {
		i.RoleSettings = []RoleSetting{{Name: "work_mem", Value: "1MB"}, {Database: "bench", Name: "work_mem", Value: "2MB"}, {Role: "postgres", Name: "work_mem", Value: "64MB"}}
	})
	// the role row (64MB) beats the database row (2MB) and the all row
	if g := Gate(gateCommon, []InstanceSettings{mine}, nil, 1); g.Err() != nil {
		t.Fatalf("precedence role over database: %v", g.Err())
	}
	// not only durability names: work_mem set for the benchmark role
	bad := inst("S1", "a", func(i *InstanceSettings) {
		i.RoleSettings = []RoleSetting{{Database: "bench", Role: "postgres", Name: "work_mem", Value: "1MB"}}
	})
	if Gate(gateCommon, []InstanceSettings{bad}, nil, 1).Err() == nil {
		t.Fatal("work_mem set for the role passed")
	}
	// the benchmark session unknown: refuse
	unk := inst("S1", "a", func(i *InstanceSettings) { i.BenchRole = "" })
	if Gate(gateCommon, []InstanceSettings{unk}, nil, 1).Err() == nil {
		t.Fatal("unknown role accepted")
	}
}

func TestSameValueNormalises(t *testing.T) {
	cases := []struct {
		a, b, unit string
		want       bool
	}{
		{"8GB", "1048576", "8kB", true}, // shared_buffers: blocks of 8 kB
		{"8GB", "8192MB", "", true},
		{"on", "true", "", true},
		{"off", "0", "", true},
		{"on", "off", "", false},
		{"5min", "300s", "", true},
		{"5min", "300000", "ms", true},
		{"64MB", "65536", "kB", true},
		{"64MB", "32MB", "", false},
		{"Scram-SHA-256", "scram-sha-256", "", true},
		{"abc", "abd", "", false},
	}
	for _, c := range cases {
		if got := sameValue(c.a, c.b, c.unit); got != c.want {
			t.Errorf("%q %q (%s): %v", c.a, c.b, c.unit, got)
		}
	}
}
