// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
)

// downRestore is a restored instance that is down until it is started; broken makes the start fail and the instance stay as it is.
type downRestore struct {
	fakeRestore
	up, broken bool
}

func (d *downRestore) RestoreStep(ctx context.Context, server string, req RestoreStepRequest) (restoreinst.StepReply, error) {
	switch {
	case req.Step == restoreinst.StepStart && d.broken:
		return restoreinst.StepReply{}, errors.New("the instance does not start")
	case req.Step == restoreinst.StepStart:
		d.up = true
	case req.Step == restoreinst.StepPromote && !d.up:
		return restoreinst.StepReply{}, errors.New("connect: no such file or directory")
	}
	return d.fakeRestore.RestoreStep(ctx, server, req)
}

func promoteRun(t *testing.T, d *downRestore, marked bool) *riRun {
	t.Helper()
	tk := &Tasks{Peers: twoServers{prim: map[int]string{1: "b"}}, Restore: d, DataDir: t.TempDir(), Self: "a"}
	r := &riRun{t: tk, in: RestoreInstanceInput{RestoreID: 5, GroupID: 1}, gp: restoreplan.GroupPlan{GroupID: 1, Backups: []string{"b"}},
		j: restorestate.Journal{RestoreID: 5, Kind: "instance"}}
	if marked {
		r.j.MarkPromoted(1)
	}
	return r
}

func TestTheInstanceOfAnInstanceRestoreIsStartedBeforeItIsPromoted(t *testing.T) {
	ctx := context.Background()
	for _, marked := range []bool{false, true} {
		d := &downRestore{}
		r := promoteRun(t, d, marked)
		for range 2 { // the second run of the step, after a promotion that was made, does the same and does no harm
			if err := r.promote(ctx, "b", RepoSpec{}); err != nil {
				t.Fatalf("marked %v: %v", marked, err)
			}
		}
		if got, want := strings.Join(d.steps, ","), "start@b,promote@b,start@b,promote@b"; got != want || !r.j.Done("promote") {
			t.Fatalf("marked %v: %s", marked, got)
		}
	}
	// it cannot start and no mark is written yet: no mark and no promotion, the way back stays open
	d := &downRestore{broken: true}
	r := promoteRun(t, d, false)
	if err := r.promote(ctx, "b", RepoSpec{}); err == nil || r.j.IsPromoted(1) || len(d.steps) != 0 {
		t.Fatalf("%v %v %v", err, r.j.Promoted, d.steps)
	}
	// after a mark the promotion judges: an instance that runs is promoted although its start was refused
	d = &downRestore{broken: true, up: true}
	r = promoteRun(t, d, true)
	if err := r.promote(ctx, "b", RepoSpec{}); err != nil || strings.Join(d.steps, ",") != "promote@b" {
		t.Fatalf("%v %v", err, d.steps)
	}
}
