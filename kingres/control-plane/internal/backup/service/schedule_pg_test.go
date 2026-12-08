// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
)

func ptr[T any](v T) *T { return &v }

// The schedules are rows that an administrator writes: every value is checked before it is stored, a name is unique, an edit counts the next time again from now, and
// a run that a schedule starts says so in its task input.
func TestTheSchedulesAreCheckedBeforeTheyAreStored(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := &recorder{}
	s.Tasks, s.Topology = rec, topo{0: "a"}

	if _, err := s.CreateSchedule(ctx, service.ScheduleRequest{Name: "n", Cron: "0 2 * * *", Kind: "full"}, "t"); !errors.Is(err, service.ErrDisabled) {
		t.Fatalf("while off: %v", err)
	}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "repo1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "main", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	repoID := r["id"].(int64)

	bad := map[string]service.ScheduleRequest{
		"no name":                     {Cron: "0 2 * * *", Kind: "full"},
		"a name on two lines":         {Name: "a\nb", Cron: "0 2 * * *", Kind: "full"},
		"no kind":                     {Name: "n", Cron: "0 2 * * *"},
		"a kind that is not one":      {Name: "n", Cron: "0 2 * * *", Kind: "verify"},
		"a cron that does not parse":  {Name: "n", Cron: "every day", Kind: "full"},
		"a zone that is not known":    {Name: "n", Cron: "0 2 * * *", Kind: "full", Timezone: "Mars/Olympus"},
		"an option that is not known": {Name: "n", Cron: "0 2 * * *", Kind: "incremental", Options: []byte(`{"bogus":true}`)},
		"fallback on a full":          {Name: "n", Cron: "0 2 * * *", Kind: "full", Options: []byte(`{"fallbackToFull":true}`)},
		"a repository that is none":   {Name: "n", Cron: "0 2 * * *", Kind: "full", RepositoryID: ptr(int64(99))},
		"a repository on a point":     {Name: "n", Cron: "*/10 * * * *", Kind: "restorePoint", RepositoryID: &repoID},
	}
	var ve *service.ValidationError
	for name, req := range bad {
		if _, err := s.CreateSchedule(ctx, req, "t"); !errors.As(err, &ve) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, req := range map[string]service.ScheduleRequest{
		"a restore point every four minutes": {Name: "n", Cron: "*/4 * * * *", Kind: "restorePoint"},
		"a backup every ten minutes":         {Name: "n", Cron: "*/10 * * * *", Kind: "full"},
	} {
		if _, err := s.CreateSchedule(ctx, req, "t"); !errors.Is(err, service.ErrIntervalTooShort) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if page, _ := s.Schedules(ctx, 10, ""); len(page.Items) != 0 {
		t.Fatalf("a refused schedule was stored: %+v", page.Items)
	}

	// a good one: the first time is in the future, in the zone it names
	got, err := s.CreateSchedule(ctx, service.ScheduleRequest{Name: "nightly", Cron: "30 1 * * *", Kind: "incremental", Timezone: "Europe/Berlin", Options: []byte(`{"fallbackToFull":true}`)}, "t")
	if err != nil {
		t.Fatal(err)
	}
	next := got["nextRunAt"].(*time.Time)
	if next == nil || !next.After(time.Now()) || next.After(time.Now().Add(25*time.Hour)) {
		t.Fatalf("the first time: %v", next)
	}
	if loc, _ := time.LoadLocation("Europe/Berlin"); next.In(loc).Hour() != 1 || next.In(loc).Minute() != 30 {
		t.Fatalf("%v is not 01:30 in Berlin", next.In(loc))
	}
	id := got["id"].(int64)
	if _, err := s.CreateSchedule(ctx, service.ScheduleRequest{Name: "nightly", Cron: "0 5 * * *", Kind: "full"}, "t"); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("a second schedule with the name: %v", err)
	}

	// a disabled schedule has no next time; an edit counts the next time again and keeps the record of the last start
	off, err := s.CreateSchedule(ctx, service.ScheduleRequest{Name: "off", Cron: "0 5 * * *", Kind: "expire", Enabled: ptr(false)}, "t")
	if err != nil || off["nextRunAt"].(*time.Time) != nil {
		t.Fatalf("%v %v", off, err)
	}
	if err := catalog.RecordScheduleStart(ctx, sys, id, time.Now(), 77); err != nil {
		t.Fatal(err)
	}
	upd, err := s.UpdateSchedule(ctx, id, service.ScheduleRequest{Name: "nightly", Cron: "0 4 * * *", Kind: "full", Timezone: "UTC"}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if n := upd["nextRunAt"].(*time.Time); n.UTC().Hour() != 4 || upd["lastTaskId"].(*int64) == nil || *upd["lastTaskId"].(*int64) != 77 {
		t.Fatalf("%v", upd)
	}
	if _, err := s.UpdateSchedule(ctx, 999, service.ScheduleRequest{Name: "x", Cron: "0 4 * * *", Kind: "full"}, "t"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("update of a schedule that is none: %v", err)
	}
	if _, err := s.Schedule(ctx, 999); !errors.Is(err, service.ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.DeleteSchedule(ctx, 999); !errors.Is(err, service.ErrNotFound) {
		t.Fatal(err)
	}

	// what the tick starts through the adapter: the run knows the schedule and the trigger, into the repository the schedule named
	if err := catalog.RecordProbe(ctx, sys, repoID, true, "", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	a := service.ScheduleStarter{S: s}
	if _, err := a.StartRun(ctx, "full", repoID, id, false, "schedule"); err != nil {
		t.Fatal(err)
	}
	in := rec.got[len(rec.got)-1].input.(jobs.RunInput)
	if in.Trigger != "schedule" || in.ScheduleID != id || in.RepositoryID != repoID || rec.got[len(rec.got)-1].actor != "schedule" {
		t.Fatalf("%+v", in)
	}
	if _, err := a.StartExpire(ctx, repoID, "schedule"); err != nil {
		t.Fatal(err)
	}
	if rec.got[len(rec.got)-1].kind != "backup.expire" {
		t.Fatalf("%+v", rec.got[len(rec.got)-1])
	}
	// a run that an administrator asks for says manual and names no schedule
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "full"}, "t"); err != nil {
		t.Fatal(err)
	}
	if in = rec.got[len(rec.got)-1].input.(jobs.RunInput); in.Trigger != "manual" || in.ScheduleID != 0 {
		t.Fatalf("%+v", in)
	}

	if err := s.DeleteSchedule(ctx, id); err != nil {
		t.Fatal(err)
	}
	if page, _ := s.Schedules(ctx, 10, ""); len(page.Items) != 1 {
		t.Fatalf("%+v", page.Items)
	}
}
