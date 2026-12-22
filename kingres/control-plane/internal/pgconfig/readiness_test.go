// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"testing"
	"time"
)

const xgName = "kingres_shard.serializable_across_groups"

// rdSrv describes one server of a readiness fixture: the value its instances run and the configuration revision it holds.
type rdSrv struct {
	id, group string
	revision  int64
	value     string // the running value on the primary instance (instance 1)
	standby   string // the running value on a standby instance (instance 101); "" for no standby
	down      bool
	pending   bool
	old       bool // a build that does not report per-instance values
	stopped   bool // the standby is not running
	dbValues  map[string]map[string]string
}

func rdSnapshot(rev int64, values []valueRow, servers ...rdSrv) *snapshot {
	meta := Setting{Name: xgName, VarType: "enum", Context: "user", EnumVals: []string{"allow", "warn", "refuse"}}
	sn := &snapshot{rev: rev, values: values, states: map[string]*StateResponse{}, stored: map[string]serverState{}, seen: map[string]time.Time{},
		metaBy: map[string]Setting{xgName: meta, "work_mem": {Name: "work_mem", VarType: "integer", Unit: "kB", Context: "user"},
			"max_connections": {Name: "max_connections", VarType: "integer", Context: "postmaster"}}, primaries: map[int32]string{}}
	for _, s := range servers {
		sn.servers = append(sn.servers, srv{ID: s.id, Group: s.group})
		if s.down {
			continue
		}
		named := func(v string) map[string]Setting {
			return map[string]Setting{xgName: {Name: xgName, Setting: v, PendingRestart: s.pending, Source: "configuration file", SourceFile: "/d/" + instance.ConfigFileName}}
		}
		st := &StateResponse{Server: s.id, Revision: s.revision, Reachable: true, DatabaseValues: s.dbValues}
		if !s.old {
			st.Observed = []string{xgName}
		}
		st.Instances = []InstanceInfo{{ID: 1, Role: "primary", Running: true, Named: named(s.value)}}
		if s.standby != "" {
			st.Instances = append(st.Instances, InstanceInfo{ID: 101, Role: "standby", Running: !s.stopped, Named: named(s.standby)})
		}
		sn.states[s.id] = st
		sn.seen[s.id] = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	}
	return sn
}

func rdRow(id, rev int64, level, scope, value string) changeRow {
	v := value
	r := changeRow{ID: id, Revision: rev, Level: level, Scope: scope, Name: xgName, New: &v}
	if value == "" {
		r.New = nil
	}
	return r
}

func rdValue(level, scope, value string, rev int64) valueRow {
	return valueRow{Level: level, Scope: scope, Name: xgName, Value: value, Revision: rev}
}

func rdEval(sn *snapshot, rows []changeRow, later map[int64]int64, filter map[string]bool, db string) (res string, items map[string]string) {
	out := evaluateReadiness(readinessInput{rows: rows, later: later, sn: sn, filter: filter, db: db, now: time.Now()})
	items = map[string]string{}
	for _, s := range out.Servers {
		items[s.ServerID] = s.Result
		for _, it := range s.Items {
			items[s.ServerID+"/"+it.State] = s.Result
		}
	}
	return out.Result, items
}

func TestReadinessReadyWhenEveryServerRunsTheValue(t *testing.T) {
	vals := []valueRow{rdValue(LevelCluster, "", "refuse", 5)}
	sn := rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse", standby: "refuse"}, rdSrv{id: "b", revision: 5, value: "refuse"}, rdSrv{id: "c", revision: 5, value: "refuse"})
	res, _ := rdEval(sn, []changeRow{rdRow(1, 5, LevelCluster, "", "refuse")}, nil, nil, "")
	if res != ReadyReady {
		t.Fatalf("result %s", res)
	}
}

// The issue's scenario: during the apply the probes saw refuse, warn, warn.
func TestReadinessMidRolloutIsNotReady(t *testing.T) {
	vals := []valueRow{rdValue(LevelCluster, "", "refuse", 5)}
	sn := rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse"}, rdSrv{id: "b", revision: 4, value: "warn"}, rdSrv{id: "c", revision: 5, value: "warn"})
	out := evaluateReadiness(readinessInput{rows: []changeRow{rdRow(1, 5, LevelCluster, "", "refuse")}, sn: sn, now: time.Now()})
	if out.Result != ReadyNotReady {
		t.Fatalf("result %s", out.Result)
	}
	if len(out.Outstanding) != 2 || out.Outstanding[0].ServerID != "b" || out.Outstanding[1].ServerID != "c" || out.Outstanding[0].State != ItemWaiting {
		t.Errorf("outstanding %+v", out.Outstanding)
	}
	// Server c holds the new revision and still runs the old value: it must not be certified.
	for _, s := range out.Servers {
		if s.ServerID == "c" && s.Items[0].State != ItemWaiting {
			t.Errorf("c %+v", s.Items[0])
		}
	}
}

// A member that is down is unknown, never ready; when it returns and answers it is ready.
func TestReadinessOfflineMemberThenReturns(t *testing.T) {
	vals := []valueRow{rdValue(LevelCluster, "", "refuse", 5)}
	rows := []changeRow{rdRow(1, 5, LevelCluster, "", "refuse")}
	sn := rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse"}, rdSrv{id: "b", down: true})
	res, _ := rdEval(sn, rows, nil, nil, "")
	if res != ReadyUnknown {
		t.Fatalf("down member: %s", res)
	}
	sn = rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse"}, rdSrv{id: "b", revision: 5, value: "warn"})
	if res, _ = rdEval(sn, rows, nil, nil, ""); res != ReadyNotReady {
		t.Fatalf("returned with the old value: %s", res)
	}
	sn = rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse"}, rdSrv{id: "b", revision: 5, value: "refuse"})
	if res, _ = rdEval(sn, rows, nil, nil, ""); res != ReadyReady {
		t.Fatalf("caught up: %s", res)
	}
}

// A primary switch during the rollout: the standby that would be promoted still holds the old value.
func TestReadinessStandbyWithOldValueBlocksReady(t *testing.T) {
	vals := []valueRow{rdValue(LevelCluster, "", "refuse", 5)}
	rows := []changeRow{rdRow(1, 5, LevelCluster, "", "refuse")}
	sn := rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse", standby: "warn"}, rdSrv{id: "b", revision: 5, value: "refuse"})
	sn.primaries[1] = "b"
	out := evaluateReadiness(readinessInput{rows: rows, sn: sn, now: time.Now()})
	if out.Result != ReadyNotReady {
		t.Fatalf("result %s", out.Result)
	}
	var found bool
	for _, s := range out.Servers {
		for _, in := range s.Instances {
			if in.InstanceID == 101 && in.State == ItemWaiting && in.Detail != nil {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("the standby instance is not reported: %+v", out.Servers)
	}
	if len(out.Primaries) != 1 || out.Primaries[0].ServerID != "b" {
		t.Errorf("primaries %+v", out.Primaries)
	}
	// The same standby, not running: unknown (it reads the configuration when it starts, which was not observed).
	sn = rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse", standby: "refuse", stopped: true})
	if res, _ := rdEval(sn, rows, nil, nil, ""); res != ReadyUnknown {
		t.Errorf("stopped standby: %s", res)
	}
}

func TestReadinessSupersededNeverCertified(t *testing.T) {
	// The change set refuse; a later change set allow, and the servers already run allow: the old change is superseded, not ready.
	vals := []valueRow{rdValue(LevelCluster, "", "allow", 6)}
	sn := rdSnapshot(6, vals, rdSrv{id: "a", revision: 6, value: "allow"}, rdSrv{id: "b", revision: 6, value: "allow"})
	out := evaluateReadiness(readinessInput{rows: []changeRow{rdRow(1, 5, LevelCluster, "", "refuse")}, later: map[int64]int64{1: 2}, sn: sn, now: time.Now()})
	if out.Result != ReadySuperseded || out.Changes[0].SupersededBy == nil || *out.Changes[0].SupersededBy != 2 {
		t.Fatalf("%+v", out.Changes)
	}
	// A server that still holds the old value cannot turn the newer configuration into ready either.
	sn = rdSnapshot(6, vals, rdSrv{id: "a", revision: 5, value: "refuse"}, rdSrv{id: "b", revision: 6, value: "allow"})
	out = evaluateReadiness(readinessInput{rows: []changeRow{rdRow(1, 5, LevelCluster, "", "refuse")}, later: map[int64]int64{1: 2}, sn: sn, now: time.Now()})
	if out.Result != ReadySuperseded {
		t.Fatalf("result %s", out.Result)
	}
	// The newer change itself: server a holds revision 5, b runs the new value at 6.
	newer := []changeRow{rdRow(2, 6, LevelCluster, "", "allow")}
	if res, _ := rdEval(sn, newer, nil, nil, ""); res != ReadyNotReady {
		t.Fatalf("newer change with a server behind: %s", res)
	}
}

func TestReadinessOverridesAndRestart(t *testing.T) {
	rows := []changeRow{rdRow(1, 5, LevelCluster, "", "refuse")}
	// A server level value wins on b.
	vals := []valueRow{rdValue(LevelCluster, "", "refuse", 5), rdValue(LevelServer, "b", "warn", 3)}
	sn := rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse"}, rdSrv{id: "b", revision: 5, value: "warn"})
	out := evaluateReadiness(readinessInput{rows: rows, sn: sn, now: time.Now()})
	if out.Result != ReadyBlocked {
		t.Fatalf("server override: %s", out.Result)
	}
	for _, s := range out.Servers {
		if s.ServerID == "b" && (s.Items[0].State != ItemOverridden || s.Items[0].OverriddenBy == nil || *s.Items[0].OverriddenBy != "server@b") {
			t.Errorf("b %+v", s.Items[0])
		}
	}
	// A database level value of the asked database wins in that database.
	vals = []valueRow{rdValue(LevelCluster, "", "refuse", 5), rdValue(LevelDatabase, "sales", "warn", 4)}
	sn = rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse"})
	if res, _ := rdEval(sn, rows, nil, nil, "sales"); res != ReadyBlocked {
		t.Fatalf("database override: %s", res)
	}
	if res, _ := rdEval(sn, rows, nil, nil, "other"); res != ReadyReady {
		t.Fatalf("other database: %s", res)
	}
	// A pending restart is blocked.
	vals = []valueRow{rdValue(LevelCluster, "", "refuse", 5)}
	sn = rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "warn", pending: true})
	if res, _ := rdEval(sn, rows, nil, nil, ""); res != ReadyBlocked {
		t.Fatalf("pending restart: %s", res)
	}
}

func TestReadinessScopeAndFilter(t *testing.T) {
	// A server level change concerns one server only; the others are not looked at.
	vals := []valueRow{rdValue(LevelServer, "a", "refuse", 5)}
	rows := []changeRow{rdRow(1, 5, LevelServer, "a", "refuse")}
	sn := rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse"}, rdSrv{id: "b", down: true})
	out := evaluateReadiness(readinessInput{rows: rows, sn: sn, now: time.Now()})
	if out.Result != ReadyReady || len(out.Servers) != 1 {
		t.Fatalf("%s %+v", out.Result, out.Servers)
	}
	// A cluster change narrowed to the entry nodes that matter ignores a server that is down.
	vals = []valueRow{rdValue(LevelCluster, "", "refuse", 5)}
	rows = []changeRow{rdRow(1, 5, LevelCluster, "", "refuse")}
	sn = rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse"}, rdSrv{id: "b", down: true})
	if res, _ := rdEval(sn, rows, nil, map[string]bool{"a": true}, ""); res != ReadyReady {
		t.Fatalf("filtered: %s", res)
	}
	if res, _ := rdEval(sn, rows, nil, nil, ""); res != ReadyUnknown {
		t.Fatalf("unfiltered: %s", res)
	}
	// A server group level change with no server in the group cannot be certified.
	vals = []valueRow{rdValue(LevelServerGroup, "rack1", "refuse", 5)}
	rows = []changeRow{rdRow(1, 5, LevelServerGroup, "rack1", "refuse")}
	sn = rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse"})
	if res, _ := rdEval(sn, rows, nil, nil, ""); res != ReadyUnknown {
		t.Fatalf("empty group: %s", res)
	}
}

func TestReadinessRemovalAndOlderBuild(t *testing.T) {
	// A removed cluster value: no stored value applies; a server that still reads it from the override file waits.
	rows := []changeRow{rdRow(1, 5, LevelCluster, "", "")}
	sn := rdSnapshot(5, nil, rdSrv{id: "a", revision: 5, value: "refuse"})
	if res, _ := rdEval(sn, rows, nil, nil, ""); res != ReadyNotReady {
		t.Fatalf("still from the override file: %s", res)
	}
	st := sn.states["a"]
	in := st.Instances[0]
	ns := in.Named[xgName]
	ns.Source, ns.SourceFile = "default", ""
	in.Named[xgName] = ns
	if res, _ := rdEval(sn, rows, nil, nil, ""); res != ReadyReady {
		t.Fatalf("back on the default: %s", res)
	}
	// A server of an older build reports no per-instance values: unknown.
	vals := []valueRow{rdValue(LevelCluster, "", "refuse", 5)}
	sn = rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, value: "refuse", old: true})
	if res, _ := rdEval(sn, []changeRow{rdRow(1, 5, LevelCluster, "", "refuse")}, nil, nil, ""); res != ReadyUnknown {
		t.Fatalf("older build: %s", res)
	}
}

func TestReadinessDatabaseLevel(t *testing.T) {
	vals := []valueRow{rdValue(LevelDatabase, "sales", "refuse", 5)}
	rows := []changeRow{rdRow(1, 5, LevelDatabase, "sales", "refuse")}
	ok := map[string]map[string]string{"sales": {xgName: "refuse"}}
	old := map[string]map[string]string{"sales": {xgName: "warn"}}
	none := map[string]map[string]string{"sales": {}}
	if res, _ := rdEval(rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, dbValues: ok}, rdSrv{id: "b", revision: 5, dbValues: ok}), rows, nil, nil, ""); res != ReadyReady {
		t.Fatalf("both set: %s", res)
	}
	if res, _ := rdEval(rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, dbValues: ok}, rdSrv{id: "b", revision: 5, dbValues: old}), rows, nil, nil, ""); res != ReadyNotReady {
		t.Fatalf("one old: %s", res)
	}
	if res, _ := rdEval(rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, dbValues: ok}, rdSrv{id: "b", revision: 5}), rows, nil, nil, ""); res != ReadyUnknown {
		t.Fatalf("not read: %s", res)
	}
	// Removal of a database value: effective when none is set, waiting when still set.
	rm := []changeRow{rdRow(2, 6, LevelDatabase, "sales", "")}
	if res, _ := rdEval(rdSnapshot(6, nil, rdSrv{id: "a", revision: 6, dbValues: none}), rm, nil, nil, ""); res != ReadyReady {
		t.Fatalf("removed: %s", res)
	}
	if res, _ := rdEval(rdSnapshot(6, nil, rdSrv{id: "a", revision: 6, dbValues: ok}), rm, nil, nil, ""); res != ReadyNotReady {
		t.Fatalf("removal not done: %s", res)
	}
	out := evaluateReadiness(readinessInput{rows: rows, sn: rdSnapshot(5, vals, rdSrv{id: "a", revision: 5, dbValues: ok}), now: time.Now()})
	if out.Changes[0].SessionEffect != EffectNewOnly || !out.Coverage.SessionRenewalRequired || out.Coverage.ExistingSessions != EffectNewOnly {
		t.Errorf("coverage %+v %+v", out.Changes[0], out.Coverage)
	}
}

func TestSessionEffectByContext(t *testing.T) {
	for _, c := range []struct {
		ctx, level, want string
	}{
		{"user", LevelCluster, EffectFollowReload}, {"superuser", LevelServer, EffectFollowReload}, {"sighup", LevelCluster, EffectFollowReload},
		{"backend", LevelCluster, EffectNewOnly}, {"superuser-backend", LevelCluster, EffectNewOnly}, {"postmaster", LevelCluster, EffectRestart},
		{"user", LevelDatabase, EffectNewOnly},
	} {
		if got := sessionEffectOf(Setting{Context: c.ctx}, true, c.level); got != c.want {
			t.Errorf("%s/%s: %s, want %s", c.ctx, c.level, got, c.want)
		}
	}
	if sessionEffectOf(Setting{}, false, LevelCluster) != EffectNewOnly {
		t.Error("an unknown parameter is the weakest")
	}
}

func TestSamePrimaries(t *testing.T) {
	if !samePrimaries(map[int32]string{1: "a"}, map[int32]string{1: "a"}) || samePrimaries(map[int32]string{1: "a"}, map[int32]string{1: "b"}) || samePrimaries(map[int32]string{1: "a"}, nil) {
		t.Error("samePrimaries")
	}
}
