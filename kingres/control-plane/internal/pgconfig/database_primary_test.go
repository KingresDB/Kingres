// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestDatabaseBehind(t *testing.T) {
	st := func(role string, have map[string]string) *StateResponse {
		in := InstanceInfo{ID: 101, Role: role, Running: true, DatabaseValues: map[string]map[string]string{}}
		if have != nil {
			in.DatabaseValues["app"] = have
		}
		return &StateResponse{Instances: []InstanceInfo{{ID: 1, Role: "standby", Running: true}, in}}
	}
	set := ApplyRequest{Databases: map[string]map[string]string{"app": {"work_mem": "7MB", "application_name": "a, b"}}}
	gone := ApplyRequest{Removed: map[string][]string{"app": {"work_mem"}}}
	for _, c := range []struct {
		name string
		st   *StateResponse
		req  ApplyRequest
		want bool
	}{
		{"holds the values", st("primary", map[string]string{"work_mem": "7MB", "application_name": "a, b"}), set, false},
		{"lacks a value", st("primary", map[string]string{"application_name": "a, b"}), set, true},
		{"another value", st("primary", map[string]string{"work_mem": "4MB", "application_name": "a, b"}), set, true},
		{"a standby replays", st("standby", map[string]string{}), set, false},
		{"the database is not there", st("primary", nil), set, false},
		{"a removed value is still set", st("primary", map[string]string{"work_mem": "7MB"}), gone, true},
		{"removed", st("primary", map[string]string{}), gone, false},
		{"an older build", &StateResponse{Instances: []InstanceInfo{{ID: 1, Role: "primary", Running: true}}}, set, false},
	} {
		if got := databaseBehind(c.st, c.req); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The readiness of a database value follows the role of the instances, not their numbers.
func TestReadinessOfADatabaseValueByInstance(t *testing.T) {
	v := "7MB"
	sn := &snapshot{values: []valueRow{{Level: LevelDatabase, Scope: "app", Name: "work_mem", Value: v}}, seen: map[string]time.Time{}}
	row := changeRow{Level: LevelDatabase, Scope: "app", Name: "work_mem", New: &v}
	has, lacks := map[string]map[string]string{"app": {"work_mem": v}}, map[string]map[string]string{"app": {}}
	eval := func(instances ...InstanceInfo) string {
		var item api.ConfigReadinessItem
		// The set of the server as a whole lacks the value: it must not be read when the instances report their own.
		readDatabaseRow(&item, sn, &StateResponse{Instances: instances, DatabaseValues: lacks}, row, "work_mem")
		return string(item.State)
	}
	standby1 := InstanceInfo{ID: 1, Role: "standby", Running: true, DatabaseValues: has}
	primary := InstanceInfo{ID: 101, Role: "primary", Running: true, DatabaseValues: has}
	if got := eval(standby1, primary); got != string(ItemEffective) {
		t.Errorf("both hold it: %s", got)
	}
	if got := eval(standby1); got != string(ItemEffective) {
		t.Errorf("a server with no primary: %s", got)
	}
	primary.DatabaseValues = lacks
	if got := eval(standby1, primary); got != string(ItemWaiting) {
		t.Errorf("the primary lacks it: %s", got)
	}
	primary.DatabaseValues, primary.Running = nil, false
	if got := eval(standby1, primary); got != string(ItemUnknown) {
		t.Errorf("the primary is not running: %s", got)
	}
}

// A removed setting is reset only where its own value is left: a value that somebody set by hand afterwards stays.
func TestRemovedDatabaseValueIsResetOnlyWhereItIsLeftOver(t *testing.T) {
	req := ApplyRequest{Removed: map[string][]string{"app": {"work_mem"}}, Leftover: map[string]map[string][]string{"app": {"work_mem": {"4MB", "7MB"}}}}
	st := func(v string) *StateResponse {
		return &StateResponse{Instances: []InstanceInfo{{ID: 1, Role: "primary", Running: true, DatabaseValues: map[string]map[string]string{"app": {"work_mem": v}}}}}
	}
	for v, want := range map[string]bool{"4MB": true, "7MB": true, "9MB": false} {
		if got := databaseBehind(st(v), req); got != want {
			t.Errorf("%s: %v, want %v", v, got, want)
		}
	}
	// what the servers of an older leader send
	req.Leftover = nil
	if !databaseBehind(st("9MB"), req) {
		t.Error("a request without the stored values resets as before")
	}
}

// Spaces and quotes are part of a value.
func TestDatabaseValuesAreComparedExactly(t *testing.T) {
	for _, c := range []struct {
		name, held, stored string
		behind             bool
	}{
		{"application_name", "myapp", "my app", true},
		{"application_name", `"myapp"`, "myapp", true},
		{"application_name", "my app", "my app", false},
		{"application_name", `my "app"`, `my "app"`, false},
	} {
		st := &StateResponse{Instances: []InstanceInfo{{ID: 1, Role: "primary", Running: true, DatabaseValues: map[string]map[string]string{"app": {c.name: c.held}}}}}
		if got := databaseBehind(st, ApplyRequest{Databases: map[string]map[string]string{"app": {c.name: c.stored}}}); got != c.behind {
			t.Errorf("%+v: behind %v", c, got)
		}
	}
}

// The exact comparison rests on this: PostgreSQL rewrites the text of a value only for the quoted list parameters
// (GUC_LIST_QUOTE in guc_parameters.dat), and none of them can be set for a database.
func TestNoDatabaseSettingIsRewrittenByPostgreSQL(t *testing.T) {
	for _, n := range []string{"local_preload_libraries", "oauth_validator_libraries", "output_plugin_libraries", "search_path",
		"session_preload_libraries", "shared_preload_libraries", "temp_tablespaces", "unix_socket_directories"} {
		if !Dropped(n) {
			t.Errorf("%s can be set: compare it as PostgreSQL stores it", n)
		}
	}
}
