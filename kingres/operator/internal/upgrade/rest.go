// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"strings"
	"time"
)

// ServerInfo is what the status of the upgrade says of one server.
type ServerInfo struct {
	ID           string
	Version      string
	FromImage    bool
	Orchestrator string
}

// StatusInfo is the answer of getUpgradeStatus, as far as the operator reads it.
type StatusInfo struct {
	State    string
	Target   string
	ImageRun bool
	Variant  string
	TaskID   int64
	Awaiting *Awaiting
	Servers  []ServerInfo
}

// StartBody is the body of startUpgrade that the operator sends: the driver is always "operator".
type StartBody struct {
	Version             string
	ConfirmBackup       bool
	AcceptOutageGroups  []int64
	AcceptVisibilityGap bool
	ApprovedBy          string
	ImageDigest         string
}

// API is the REST client of kingresd for the operations of the image run: the operations of the closed table of the operator (internal/kingres) that belong to the Upgrade tag, and
// getTask. Every method takes the server id and the bearer token of the operator's account.
type API interface {
	UpgradeStatus(ctx context.Context, id, bearer string) (StatusInfo, error)
	UpgradePreflight(ctx context.Context, id, bearer, version string) (Preflight, error)
	UpgradeRelease(ctx context.Context, id, bearer, version string) (ReleaseState, error)
	FetchUpgradeRelease(ctx context.Context, id, bearer, version string) error
	StartUpgrade(ctx context.Context, id, bearer string, b StartBody) (int64, error)
	// Task reads a task: its state and, when it failed, the message, or the detail of a paused task.
	Task(ctx context.Context, id, bearer string, taskID int64) (state, message string, err error)
}

// REST is the Driver over the REST API of the leader's server.
type REST struct {
	API    API
	ID     string
	Bearer string
}

var _ Driver = REST{}

// Capability reads the status: the image run is offered when every server runs a kingresd that has it, from the image, under Kubernetes.
func (d REST) Capability(ctx context.Context) (Capability, error) {
	st, err := d.API.UpgradeStatus(ctx, d.ID, d.Bearer)
	if err != nil {
		return Capability{}, err
	}
	var bad []string
	for _, s := range st.Servers {
		if !s.FromImage || s.Orchestrator != "kubernetes" {
			bad = append(bad, s.ID)
		}
	}
	switch {
	case len(st.Servers) == 0:
		return Capability{Reason: ReasonNoImageRun, Message: "no server answered the status of the upgrade"}, nil
	case !st.ImageRun:
		return Capability{Reason: ReasonNoImageRun, Message: "a server runs a version of KingresDB that has no image run: the step into the first version that has it is the manual procedure (docs/guide/kubernetes.md)"}, nil
	case len(bad) > 0:
		return Capability{Reason: ReasonNotAllImage, Message: "server(s) " + strings.Join(bad, ", ") + " do not run from the container image under Kubernetes: use the manual procedure (docs/guide/kubernetes.md)"}, nil
	}
	return Capability{Offered: true}, nil
}

// Release reads the release and the setting that allows a fetch.
func (d REST) Release(ctx context.Context, version string) (ReleaseState, error) {
	return d.API.UpgradeRelease(ctx, d.ID, d.Bearer, version)
}

// Fetch asks for the fetch of a release.
func (d REST) Fetch(ctx context.Context, version string) error {
	return d.API.FetchUpgradeRelease(ctx, d.ID, d.Bearer, version)
}

// Preflight runs the preflight for the operator's start.
func (d REST) Preflight(ctx context.Context, version string) (Preflight, error) {
	return d.API.UpgradePreflight(ctx, d.ID, d.Bearer, version)
}

// Start starts the run. The caller has checked MissingConfirmations.
func (d REST) Start(ctx context.Context, r Request) (int64, error) {
	groups, err := r.Confirmations.OutageGroups()
	if err != nil {
		return 0, err
	}
	return d.API.StartUpgrade(ctx, d.ID, d.Bearer, StartBody{Version: r.TargetVersion, ConfirmBackup: r.Confirmations.BackupConfirmed, AcceptOutageGroups: groups,
		AcceptVisibilityGap: r.Confirmations.AcceptVisibilityGap, ApprovedBy: r.ApprovedBy, ImageDigest: r.ImageDigest})
}

// Run reads the status and the task of the run.
func (d REST) Run(ctx context.Context, runID int64) (Run, error) {
	st, err := d.API.UpgradeStatus(ctx, d.ID, d.Bearer)
	if err != nil {
		return Run{}, err
	}
	state, msg, err := d.API.Task(ctx, d.ID, d.Bearer, runID)
	if err != nil {
		return Run{}, err
	}
	out := Run{Phase: phaseOf(state), Detail: msg, State: st.State}
	// the status says what the unfinished run awaits; it is the run of this id only when the ids agree (the server never publishes a marker of a run that is not running)
	if st.TaskID == runID && out.Phase == PhaseRunning {
		out.Awaiting = st.Awaiting
	}
	return out, nil
}

// CurrentRun returns the unfinished run that the status names.
func (d REST) CurrentRun(ctx context.Context) (int64, string, error) {
	st, err := d.API.UpgradeStatus(ctx, d.ID, d.Bearer)
	if err != nil {
		return 0, "", err
	}
	return st.TaskID, st.Target, nil
}

// phaseOf maps the state of a task to the phase of a run. A task that is pending, or running, or waiting for its next poll is running.
func phaseOf(state string) string {
	switch state {
	case "pending", "running":
		return PhaseRunning
	case "paused":
		return PhasePaused
	case "done", "succeeded":
		return PhaseDone
	case "canceled", "cancelled":
		return PhaseCancelled
	}
	return PhaseFailed
}

// Since is a helper for tests: the zero time is not an identity of a wait.
func (a Awaiting) Valid() bool { return a.Server != "" && !a.Since.Equal(time.Time{}) }
