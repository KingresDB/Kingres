// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// backup.maxParallelGroups: the groups of a run are cut into sets of that many, and a set is one step.
func TestTheGroupsOfARunAreCutIntoSetsOfTheParallelism(t *testing.T) {
	for _, tc := range []struct {
		parallel int
		groups   []int
		want     [][]int
	}{
		{0, []int{0, 1, 2}, [][]int{{0}, {1}, {2}}},
		{1, []int{0, 1, 2}, [][]int{{0}, {1}, {2}}},
		{2, []int{0, 1, 2}, [][]int{{0, 1}, {2}}},
		{3, []int{0, 1, 2}, [][]int{{0, 1, 2}}},
		{16, []int{0, 1}, [][]int{{0, 1}}},
	} {
		if got := (RunInput{Groups: tc.groups, Parallel: tc.parallel}).batches(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parallel %d: %v, want %v", tc.parallel, got, tc.want)
		}
	}
	tk := &Tasks{}
	raw, _ := json.Marshal(RunInput{RepositoryID: 1, Kind: "full", Groups: []int{0, 1, 2}, Parallel: 2})
	steps, err := tk.runDefinition().Dynamic(raw)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range steps {
		names = append(names, s.Name)
	}
	if strings.Join(names, "|") != "Record the run|Take the restore point before the run|Back up groups 0, 1|Back up group 2|Take the restore point after the run|Finish the run" {
		t.Fatalf("%v", names)
	}
	raw, _ = json.Marshal(RunInput{RepositoryID: 1, Kind: "full", Groups: []int{0, 1}})
	steps, _ = tk.runDefinition().Dynamic(raw)
	if steps[2].Name != "Back up group 0" || steps[3].Name != "Back up group 1" {
		t.Fatalf("without the setting each group is a step of its own: %s, %s", steps[2].Name, steps[3].Name)
	}
}

// A run with two groups at once backs both up and records both, as one after the other does.
func TestARunWithTwoGroupsAtOnceBacksUpBoth(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a", 1: "b"})
	initFake(t, r, fake)
	tk := r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0, 1}, Trigger: "manual", Parallel: 2})
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if bs := r.backups(); len(bs) != 2 || backupsOf(bs, "full") != 2 {
		t.Fatalf("%+v", bs)
	}
	runRow, err := catalog.RunOfTask(context.Background(), r.sys, tk.ID)
	if err != nil || runRow.State != "complete" {
		t.Fatalf("%+v %v", runRow, err)
	}
	groups, _ := catalog.RunGroups(context.Background(), r.sys, runRow.ID)
	for g := 0; g < 2; g++ {
		var d groupDoc
		_ = json.Unmarshal(groups[g], &d)
		if d.State != "complete" || d.Label == "" {
			t.Errorf("group %d: %+v", g, d)
		}
	}
}

// The limits of the scratch restore are the four settings, as the engine reads them.
func TestLimitsAreTheFourSettings(t *testing.T) {
	s := settings.Defaults()
	s.Verification.AmcheckRelations, s.Verification.MaxGigabytes, s.Restore.KeepScratchOnFailure, s.Restore.ScratchPerServer = 7, 3, true, 2
	got := LimitsOf(s)
	if got.AmcheckRelations != 7 || got.MaxBytes != 3<<30 || !got.KeepScratchOnFailure || got.ScratchPerServer != 2 {
		t.Fatalf("%+v", got)
	}
	if d := LimitsOf(settings.Defaults()); d.MaxBytes != 0 || d.KeepScratchOnFailure || d.AmcheckRelations != 20 || d.ScratchPerServer != 1 {
		t.Fatalf("the defaults: %+v", d)
	}
}
