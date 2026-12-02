// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// stored fakes the values of kingres_cp.config_value (the same map for the cluster level and for every level).
func stored(m map[string]string) func(context.Context, []string, bool) (map[string]string, error) {
	return func(_ context.Context, names []string, _ bool) (map[string]string, error) {
		out := map[string]string{}
		for _, n := range names {
			if v, ok := m[n]; ok {
				out[n] = v
			}
		}
		return out, nil
	}
}

// pgCronCluster is a cluster whose registry has an entry with the library pg_cron and the setting cron.database_name (the names of the real entry), loaded on every
// server, with nothing stored and no server running a value.
func pgCronCluster(t *testing.T, ids ...string) *extCluster {
	t.Helper()
	c := newExtCluster(t, ids...)
	e := extregistry.Entry{Name: "fx_pgcron", Summary: "fx_pgcron", Status: extregistry.StatusSupported, Classes: []string{"preload", "workers"}, Placement: extregistry.PlacementMapGroup,
		Versions: []extregistry.MajorVersions{{Major: 18, Versions: []string{"1.0"}, Default: "1.0"}}, Bundled: true, Contrib: true, TestedVersion: "1.0",
		Preload: []string{"pg_cron"}, PreloadRank: 30, NeedsPreload: true,
		Settings: []extregistry.RequiredSetting{{Name: "cron.database_name", DatabaseName: true, Why: "the scheduler works in one database"}}}
	reg, err := fixtureRegistry(t).With(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range c.ops {
		o.ExtRegistry = reg
		o.storedConfigOverride = stored(map[string]string{})
	}
	for _, s := range c.cp.states {
		s.Preload = append(s.Preload, "pg_cron")
	}
	return c
}

// The database that cron.database_name names is not dropped (M2 of the first review, N-M1 of the second): stored, or still run by a server after the value was removed.
func TestTheDatabaseOfPgCronIsNotDropped(t *testing.T) {
	c := pgCronCluster(t, "a", "b")
	o := c.leader()
	ctx := context.Background()
	// stored: refused before anything else is read
	o.storedConfigOverride = stored(map[string]string{"cron.database_name": "cr"})
	_, err := o.PrepareDropDatabase(ctx, "cr")
	p := wantCode(t, err, problem.Conflict)
	for _, want := range []string{"cron.database_name", "DELETE /databases/cr/extensions/pg_cron", "value null", "restart"} {
		if !strings.Contains(p.Detail, want) {
			t.Errorf("the problem does not say %q: %s", want, p.Detail)
		}
	}
	// another database, nothing stored, nothing run: allowed
	o.storedConfigOverride = stored(map[string]string{})
	for _, db := range []string{"cr", "other"} {
		if err := o.guardCronDatabase(ctx, db); err != nil {
			t.Errorf("%s with nothing stored or run: %v", db, err)
		}
	}
	// the value was removed, and one server has not been restarted: it still runs it
	c.cp.states["b"].Settings["cron.database_name"] = "cr"
	err = o.guardCronDatabase(ctx, "cr")
	p = wantCode(t, err, problem.Conflict)
	if !strings.Contains(p.Detail, "server b runs") || !strings.Contains(p.Detail, "restarted") {
		t.Errorf("the running value is not named: %s", p.Detail)
	}
	if err := o.guardCronDatabase(ctx, "other"); err != nil {
		t.Errorf("another database while a server runs the value: %v", err)
	}
	delete(c.cp.states["b"].Settings, "cron.database_name")
	// a server that cannot be read while pg_cron is loaded: not known, refused
	c.cp.down["b"] = true
	p = wantCode(t, o.guardCronDatabase(ctx, "cr"), problem.Conflict)
	if !strings.Contains(p.Detail, "cannot be read") {
		t.Errorf("an unreadable server: %s", p.Detail)
	}
	// ... but no library loaded anywhere: the setting cannot be in force
	for _, s := range c.cp.states {
		s.Preload = []string{"kingres_shard"}
	}
	if err := o.guardCronDatabase(ctx, "cr"); err != nil {
		t.Errorf("pg_cron is not loaded anywhere: %v", err)
	}
	// a registry without the setting guards nothing
	o.ExtRegistry = fixtureRegistry(t)
	o.storedConfigOverride = stored(map[string]string{"cron.database_name": "cr"})
	if err := o.guardCronDatabase(ctx, "cr"); err != nil {
		t.Errorf("a registry without the setting: %v", err)
	}
}

// The step looks again (a configuration change between the request and the step may have named the database): the drop does not run.
func TestTheDropStepAsksTheGuardAgain(t *testing.T) {
	c := pgCronCluster(t, "a")
	o := c.leader()
	in, _ := json.Marshal(dropParams{Name: "cr"})
	env := &task.Env{Task: task.Task{Input: in}}
	o.storedConfigOverride = stored(map[string]string{"cron.database_name": "cr"})
	err := o.stepDropDB(context.Background(), env)
	if err == nil || !strings.Contains(err.Error(), "database of pg_cron") {
		t.Fatalf("the drop step did not stop at the guard: %v", err)
	}
}

// A library is not removed while values are stored for its settings, at any level (L3, N-L1): the order is values first, then the library.
func TestPreloadRemovalIsRefusedWhileSettingsAreStored(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	c.leader().storedConfigOverride = stored(map[string]string{"fxlib.mode": "on"})
	_, err := c.preloadIn(t, nil, false)
	p := wantCode(t, err, problem.Conflict)
	for _, want := range []string{"fxlib", "fxlib.mode", "value null", "every level"} {
		if !strings.Contains(p.Detail, want) {
			t.Errorf("the problem does not say %q: %s", want, p.Detail)
		}
	}
	// a value stored below the cluster level is seen too: the guard must ask for every level
	asked := false
	c.leader().storedConfigOverride = func(_ context.Context, names []string, all bool) (map[string]string, error) {
		asked = all
		if all {
			return map[string]string{"fxlib.mode": "off"}, nil
		}
		return map[string]string{}, nil
	}
	if _, err := c.preloadIn(t, nil, false); err == nil || !asked {
		t.Errorf("a value stored at the server level was not looked for (asked every level: %v, err %v)", asked, err)
	}
	// once the value is removed the removal goes on, and a library that stays is no business of the guard
	c.leader().storedConfigOverride = stored(map[string]string{})
	if _, err := c.preloadIn(t, nil, false); err != nil {
		t.Errorf("removal without stored values: %v", err)
	}
	c.leader().storedConfigOverride = stored(map[string]string{"fxlib.mode": "on"})
	if _, err := c.preloadIn(t, []string{"fxlib"}, false); err != nil {
		t.Errorf("a list that keeps the library: %v", err)
	}
}

// A server whose settings cannot be read is a server that cannot be read (N-M3 of the third review): the guard of the database of pg_cron must not take an empty
// answer for "it does not run the value".
func TestAFailedSettingsReadMakesTheServerUnreadable(t *testing.T) {
	o := &Ops{ServerHost: "a"}
	o.extQueryOverride = func(_ context.Context, _, _, sql string) (string, error) {
		if strings.Contains(sql, "WHERE name IN (") {
			return "", errors.New("the query failed")
		}
		return `{"major":18,"available":{},"installed":{},"preload":"pg_cron","configured":null,"pending":false}`, nil
	}
	st, err := pgExtReader{o: o}.ServerState(context.Background(), "a", "postgres", nil)
	if err == nil || st.Reachable || !strings.Contains(err.Error(), "settings of server a") {
		t.Fatalf("a failed read of pg_settings: %+v %v", st, err)
	}
	o.extQueryOverride = func(_ context.Context, _, _, sql string) (string, error) {
		if strings.Contains(sql, "WHERE name IN (") {
			return "not json", nil
		}
		return `{"major":18,"available":{},"installed":{},"preload":"","configured":null,"pending":false}`, nil
	}
	if _, err := (pgExtReader{o: o}).ServerState(context.Background(), "a", "postgres", nil); err == nil {
		t.Error("an answer that is not JSON must fail the read")
	}
}
