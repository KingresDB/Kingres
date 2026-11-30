// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// stored fakes the cluster-level values of kingres_cp.config_value.
func stored(m map[string]string) func(context.Context, []string) (map[string]string, error) {
	return func(_ context.Context, names []string) (map[string]string, error) {
		out := map[string]string{}
		for _, n := range names {
			if v, ok := m[n]; ok {
				out[n] = v
			}
		}
		return out, nil
	}
}

// The database that cron.database_name names is not dropped (M2 of the review): pg_cron's launcher would restart in a loop without it.
func TestTheDatabaseOfPgCronIsNotDropped(t *testing.T) {
	o := &Ops{ExtRegistry: nil}
	o.storedConfigOverride = stored(map[string]string{"cron.database_name": "cr"})
	_, err := o.PrepareDropDatabase(context.Background(), "cr")
	p := wantCode(t, err, problem.Conflict)
	for _, want := range []string{"cron.database_name", "DELETE /databases/cr/extensions/pg_cron", "value null", "restart"} {
		if !strings.Contains(p.Detail, want) {
			t.Errorf("the problem does not say %q: %s", want, p.Detail)
		}
	}
	// another database is not touched by the guard: the check passes and the call goes on to the database (no instance here: it fails there, not with the guard's problem)
	if err := o.guardCronDatabase(context.Background(), "other"); err != nil {
		t.Errorf("a database that the setting does not name: %v", err)
	}
	o.storedConfigOverride = stored(map[string]string{})
	if err := o.guardCronDatabase(context.Background(), "cr"); err != nil {
		t.Errorf("no value stored: %v", err)
	}
	// a stored value in the cluster record of another build (the registry has no such setting) guards nothing
	o.storedConfigOverride = stored(map[string]string{"cron.database_name": "cr"})
	o.ExtRegistry = fixtureRegistry(t)
	if err := o.guardCronDatabase(context.Background(), "cr"); err != nil {
		t.Errorf("a registry without the setting: %v", err)
	}
}

// A library is not removed while values are stored for its settings (L3): the order is values first, then the library.
func TestPreloadRemovalIsRefusedWhileSettingsAreStored(t *testing.T) {
	c := preloadCluster(t, "a", "b")
	c.leader().storedConfigOverride = stored(map[string]string{"fxlib.mode": "on"})
	_, err := c.preloadIn(t, nil, false)
	p := wantCode(t, err, problem.Conflict)
	for _, want := range []string{"fxlib", "fxlib.mode", "value null"} {
		if !strings.Contains(p.Detail, want) {
			t.Errorf("the problem does not say %q: %s", want, p.Detail)
		}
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
