// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"testing"
)

// api is a fake of the REST client that records what it was asked.
type api struct {
	status    StatusInfo
	taskState string
	taskMsg   string
	started   []StartBody
}

func (a *api) UpgradeStatus(context.Context, string, string) (StatusInfo, error) {
	return a.status, nil
}
func (a *api) UpgradePreflight(context.Context, string, string, string) (Preflight, error) {
	return Preflight{}, nil
}
func (a *api) UpgradeRelease(context.Context, string, string, string) (ReleaseState, error) {
	return ReleaseState{Stored: true}, nil
}
func (a *api) FetchUpgradeRelease(context.Context, string, string, string) error { return nil }
func (a *api) StartUpgrade(_ context.Context, _, _ string, b StartBody) (int64, error) {
	a.started = append(a.started, b)
	return 9, nil
}
func (a *api) Task(context.Context, string, string, int64) (string, string, error) {
	return a.taskState, a.taskMsg, nil
}

func allImage() StatusInfo {
	return StatusInfo{ImageRun: true, Servers: []ServerInfo{{ID: "a.hl.n.svc", FromImage: true, Orchestrator: "kubernetes"}, {ID: "b.hl.n.svc", FromImage: true, Orchestrator: "kubernetes"}}}
}

func TestTheRESTDriverOffersTheImageRunOnlyForAnImageClusterUnderKubernetes(t *testing.T) {
	ctx := context.Background()
	if c, _ := (REST{API: &api{status: allImage()}}).Capability(ctx); !c.Offered {
		t.Errorf("%+v", c)
	}
	old := allImage()
	old.ImageRun = false
	if c, _ := (REST{API: &api{status: old}}).Capability(ctx); c.Offered || c.Reason != ReasonNoImageRun {
		t.Errorf("a version that has no image run: %+v", c)
	}
	mixed := allImage()
	mixed.Servers[1].FromImage = false
	if c, _ := (REST{API: &api{status: mixed}}).Capability(ctx); c.Offered || c.Reason != ReasonNotAllImage || c.Message == "" {
		t.Errorf("a mix: %+v", c)
	}
	plain := allImage()
	plain.Servers[0].Orchestrator = "none"
	if c, _ := (REST{API: &api{status: plain}}).Capability(ctx); c.Offered || c.Reason != ReasonNotAllImage {
		t.Errorf("a server without an orchestrator: %+v", c)
	}
	if c, _ := (REST{API: &api{}}).Capability(ctx); c.Offered {
		t.Errorf("no server: %+v", c)
	}
}

func TestTheRESTDriverReadsTheRunFromTheTaskAndTheStatus(t *testing.T) {
	ctx := context.Background()
	st := allImage()
	st.TaskID = 9
	st.State = "mixed"
	st.Awaiting = &Awaiting{Server: "a.hl.n.svc", Since: since}
	for state, want := range map[string]string{"pending": PhaseRunning, "running": PhaseRunning, "paused": PhasePaused, "done": PhaseDone, "failed": PhaseFailed, "canceled": PhaseCancelled} {
		r, err := (REST{API: &api{status: st, taskState: state}}).Run(ctx, 9)
		if err != nil || r.Phase != want {
			t.Errorf("%s: %+v %v", state, r, err)
		}
		// the marker is taken only from a run that goes on
		if (r.Awaiting != nil) != (want == PhaseRunning) {
			t.Errorf("%s: awaiting %+v", state, r.Awaiting)
		}
	}
	// the status names another run than the one asked for: nothing is awaited
	if r, _ := (REST{API: &api{status: st, taskState: "running"}}).Run(ctx, 8); r.Awaiting != nil {
		t.Errorf("another run's marker: %+v", r.Awaiting)
	}
}

func TestTheRESTDriverStartsWithTheConfirmationsAsTheyAre(t *testing.T) {
	a := &api{}
	id, err := (REST{API: a}).Start(context.Background(), goodRequest())
	if err != nil || id != 9 || len(a.started) != 1 {
		t.Fatalf("%d %v %v", id, err, a.started)
	}
	b := a.started[0]
	if b.Version != "0.3.1" || !b.ConfirmBackup || !b.AcceptVisibilityGap || len(b.AcceptOutageGroups) != 1 || b.AcceptOutageGroups[0] != 1 || b.ApprovedBy != "kubectl-edit" || b.ImageDigest != digest {
		t.Errorf("%+v", b)
	}
	// a confirmation that is false is sent as false: the driver supplies none
	r := goodRequest()
	r.Confirmations.BackupConfirmed, r.Confirmations.AcceptVisibilityGap = false, false
	_, _ = (REST{API: a}).Start(context.Background(), r)
	if b := a.started[1]; b.ConfirmBackup || b.AcceptVisibilityGap {
		t.Errorf("the driver supplied a confirmation: %+v", b)
	}
	r.Confirmations.AcceptedOutages = []string{"x"}
	if _, err := (REST{API: a}).Start(context.Background(), r); err == nil || len(a.started) != 2 {
		t.Errorf("a group that is not a number was sent: %v", err)
	}
}
