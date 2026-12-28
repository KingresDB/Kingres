// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
)

type orderedCalls struct {
	RestorePeers
	calls []string
}

func (o *orderedCalls) RestoreStep(_ context.Context, server string, req RestoreStepRequest) (restoreinst.StepReply, error) {
	if req.Step != restoreinst.StepRelease || !req.StandbysOnly {
		return restoreinst.StepReply{}, fmt.Errorf("unexpected step %q", req.Step)
	}
	o.calls = append(o.calls, fmt.Sprintf("release%d%s", req.Group, server))
	return restoreinst.StepReply{}, nil
}

type orderedHooks struct {
	ClusterHooks
	o *orderedCalls
}

func (h orderedHooks) RebuildStandbys(_ context.Context, group int) error {
	h.o.calls = append(h.o.calls, fmt.Sprintf("rebuild%d", group))
	return nil
}

// The step "Rebuild the standbys" of a cluster restore releases the standbys of every group on every server before the
// first group is rebuilt.
func TestEveryStandbyIsReleasedBeforeTheFirstIsRebuilt(t *testing.T) {
	o := &orderedCalls{}
	r := &rcRun{t: &Tasks{Restore: o}, hooks: orderedHooks{o: o}, groups: []restoreplan.GroupPlan{
		{GroupID: 0, Backups: []string{"a"}}, {GroupID: 1, Backups: []string{"b"}}, {GroupID: 2, Backups: []string{"c"}}}}
	if err := r.rebuildStandbys(context.Background(), []string{"x", "y"}, RepoSpec{}); err != nil {
		t.Fatal(err)
	}
	want := "release0x release0y release1x release1y release2x release2y rebuild0 rebuild1 rebuild2"
	if got := strings.Join(o.calls, " "); got != want {
		t.Fatalf("calls: %s", got)
	}
}
