// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// Rule 1: the three parts are off in a cluster that never changed the settings, and the defaults are the ones of section 6 of the design.
func TestDefaultsHaveEveryPartOffAndAreValid(t *testing.T) {
	d := clonesnap.Default()
	if d.Clone.Enabled || d.DatabaseSnapshots.Enabled || d.TableSnapshots.Enabled {
		t.Fatalf("a part is on by default: %+v", d)
	}
	if errs := d.Validate(); len(errs) != 0 {
		t.Fatalf("the defaults are refused: %v", errs)
	}
	want := map[string]int64{
		"clone.maxClosedSeconds": 1800, "clone.quietSeconds": 60, "clone.freeSpacePercent": 15, "clone.maxStandbyReplaySeconds": 60, "clone.walLogBelowBytes": 2 * clonesnap.GiB,
		"clone.templateMaxBytes": 10 * clonesnap.GiB, "databaseSnapshots.maxPerDatabase": 5, "databaseSnapshots.maxBytesPercent": 30, "databaseSnapshots.expireAfterDays": 0,
		"tableSnapshots.maxPerTable": 3, "tableSnapshots.maxBytes": 50 * clonesnap.GiB, "tableSnapshots.lockWaitSeconds": 30, "tableSnapshots.maxLockHoldSeconds": 600,
		"tableSnapshots.maxCopySeconds": 3600,
	}
	b, _ := json.Marshal(d)
	var m map[string]map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for path, v := range want {
		group, name, _ := strings.Cut(path, ".")
		if got := int64(m[group][name].(float64)); got != v {
			t.Errorf("%s defaults to %d, the design says %d", path, got, v)
		}
	}
	if d.Clone.Strategy != "auto" || d.Clone.FileCopyMethod != "auto" || d.Clone.RequireSharedBlocks {
		t.Errorf("strategy and file copy method default to auto and shared blocks are not required: %+v", d.Clone)
	}
}

// Every number setting has a range, every range names a setting of the document, and the two ends are accepted while one step outside is refused with the path.
func TestEveryRangeIsEnforcedAtBothEnds(t *testing.T) {
	paths := map[string]bool{}
	for _, p := range clonesnap.Paths() {
		paths[p] = true
	}
	for _, r := range clonesnap.Ranges() {
		if !paths[r.Path] {
			t.Errorf("the range %s names no setting", r.Path)
		}
		for _, c := range []struct {
			v    int64
			good bool
		}{{r.Min, true}, {r.Max, true}, {r.Min - 1, false}, {r.Max + 1, false}} {
			s := withNumber(t, clonesnap.Default(), r.Path, c.v)
			errs := s.Validate()
			if c.good && len(errs) != 0 {
				t.Errorf("%s = %d is in the range and was refused: %v", r.Path, c.v, errs)
			}
			if !c.good {
				if len(errs) != 1 || errs[0].Path != "/"+strings.ReplaceAll(r.Path, ".", "/") || errs[0].Code != "out_of_range" {
					t.Errorf("%s = %d is outside the range and gave %v", r.Path, c.v, errs)
				}
			}
		}
	}
	// every number of the document has a range
	numbers := 0
	b, _ := json.Marshal(clonesnap.Default())
	var m map[string]map[string]any
	_ = json.Unmarshal(b, &m)
	for _, g := range m {
		for _, v := range g {
			if _, ok := v.(float64); ok {
				numbers++
			}
		}
	}
	if numbers != len(clonesnap.Ranges()) {
		t.Errorf("the document has %d numbers and %d ranges", numbers, len(clonesnap.Ranges()))
	}
}

// withNumber sets one number of the settings through the JSON document (so the test reaches every setting by its path, the way a request does).
func withNumber(t *testing.T, s clonesnap.Settings, path string, v int64) clonesnap.Settings {
	t.Helper()
	b, _ := json.Marshal(s)
	var m map[string]map[string]any
	_ = json.Unmarshal(b, &m)
	group, name, _ := strings.Cut(path, ".")
	m[group][name] = v
	b, _ = json.Marshal(m)
	var out clonesnap.Settings
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEnumerationsAreRefused(t *testing.T) {
	s := clonesnap.Default()
	s.Clone.Strategy = "dump"
	s.Clone.FileCopyMethod = "reflink"
	errs := s.Validate()
	if len(errs) != 2 || errs[0].Path != "/clone/strategy" || errs[1].Path != "/clone/fileCopyMethod" || errs[0].Code != "enum" {
		t.Fatalf("%v", errs)
	}
	for _, v := range []string{"auto", "fileCopy", "walLog"} {
		s := clonesnap.Default()
		s.Clone.Strategy = v
		if len(s.Validate()) != 0 {
			t.Errorf("strategy %s is refused", v)
		}
	}
}

func TestEveryRefusedFieldIsReportedAtOnce(t *testing.T) {
	u, err := clonesnap.ParseUpdate([]byte(`{"clone":{"maxClosedSeconds":5,"quietSeconds":1},"databaseSnapshots":{"maxPerDatabase":0},"tableSnapshots":{"maxBytes":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	errs := clonesnap.Default().Apply(u).Validate()
	got := []string{}
	for _, e := range errs {
		got = append(got, e.Path)
	}
	want := "/clone/maxClosedSeconds /clone/quietSeconds /databaseSnapshots/maxPerDatabase /tableSnapshots/maxBytes"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v, want %s", got, want)
	}
}

func TestUpdateChangesOnlyWhatItNames(t *testing.T) {
	u, err := clonesnap.ParseUpdate([]byte(`{"clone":{"enabled":true,"strategy":"walLog"},"tableSnapshots":{"lockWaitSeconds":120}}`))
	if err != nil {
		t.Fatal(err)
	}
	s := clonesnap.Default().Apply(u)
	d := clonesnap.Default()
	if !s.Clone.Enabled || s.Clone.Strategy != "walLog" || s.TableSnapshots.LockWaitSeconds != 120 {
		t.Fatalf("not applied: %+v", s)
	}
	s.Clone.Enabled, s.Clone.Strategy, s.TableSnapshots.LockWaitSeconds = false, "auto", 30
	if s != d {
		t.Fatalf("something else changed: %+v", s)
	}
}

func TestParseUpdateIsStrict(t *testing.T) {
	for name, body := range map[string]string{
		"empty":            `{}`,
		"unknown group":    `{"restore":{"enabled":true}}`,
		"unknown field":    `{"clone":{"turbo":true}}`,
		"wrong type":       `{"clone":{"enabled":"yes"}}`,
		"trailing data":    `{"clone":{"enabled":true}} {}`,
		"not an object":    `[1]`,
		"snapshot of null": `null`,
	} {
		if _, err := clonesnap.ParseUpdate([]byte(body)); err == nil {
			t.Errorf("%s: %s was accepted", name, body)
		}
	}
}

// The store: no document gives the defaults, a document is laid over them, a document that cannot be read is an error and is not guessed.
func TestStoreLoadsAndSavesTheDocument(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	s, err := clonesnap.Load(ctx, conn)
	if err != nil || s != clonesnap.Default() {
		t.Fatalf("no document: %+v %v", s, err)
	}
	s.Clone.Enabled = true
	s.DatabaseSnapshots.MaxPerDatabase = 7
	if err := clonesnap.Save(ctx, conn, s); err != nil {
		t.Fatal(err)
	}
	got, err := clonesnap.Load(ctx, conn)
	if err != nil || got != s {
		t.Fatalf("saved %+v, loaded %+v %v", s, got, err)
	}
	// a document of an older version that has only the group clone: the rest is the defaults
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.cluster_setting SET value = '{"clone":{"enabled":true}}'::jsonb WHERE key = $1`, clonesnap.Key); err != nil {
		t.Fatal(err)
	}
	got, err = clonesnap.Load(ctx, conn)
	d := clonesnap.Default()
	d.Clone.Enabled = true
	if err != nil || got.DatabaseSnapshots != d.DatabaseSnapshots {
		t.Fatalf("an older document: %+v %v", got, err)
	}
	// a document with a field that this version does not know is an error
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.cluster_setting SET value = '{"clone":{"enabled":true,"turbo":1}}'::jsonb WHERE key = $1`, clonesnap.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := clonesnap.Load(ctx, conn); err == nil {
		t.Fatal("a document that cannot be read was accepted")
	}
}

// The audit event of a change names every setting that differs, with the old and the new value, and nothing else.
func TestChangesNamesOnlyWhatDiffers(t *testing.T) {
	before := clonesnap.Default()
	if got := clonesnap.Changes(before, before); len(got) != 0 {
		t.Fatalf("no change gave %v", got)
	}
	after := before
	after.Clone.Enabled = true
	after.TableSnapshots.MaxPerTable = 9
	got := clonesnap.Changes(before, after)
	if len(got) != 2 {
		t.Fatalf("two settings changed, got %v", got)
	}
	if c := got["clone.enabled"]; c.Old != false || c.New != true {
		t.Errorf("clone.enabled: %+v", c)
	}
	if c := got["tableSnapshots.maxPerTable"]; c.Old != float64(3) || c.New != float64(9) {
		t.Errorf("tableSnapshots.maxPerTable: %+v", c)
	}
}
