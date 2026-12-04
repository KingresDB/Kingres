// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgrade is the interface between the operator and phase 19's upgrade
// run for container clusters (design section 15; requirements A1 to A4 of
// phase 19). Phase 19 is built by another line of work on the branch
// p19-upgrade and its image variant does not exist yet, so this package has
// only what the operator needs to hold its side of the contract: the
// interface, the pure guards of design 15.2, an implementation that says the
// upgrade is unsupported (the decided fallback of R-P21-4) and a test double.
// The operator never chooses the order of the servers, never decides the
// run's Wait step and never pauses or cancels the run (15.1).
package upgrade

import (
	"context"
	"errors"
	"strings"
)

// ErrUnsupported is returned when the cluster has no image variant of the run:
// not every server reports packaging image and orchestrator kubernetes, or phase
// 19 has not built the variant (A1).
var ErrUnsupported = errors.New("the upgrade of a container cluster is not supported by this cluster or by this version of kingresd")

// Confirmations are the person's confirmations of the start request (A4: the
// backup exists and is restorable, the outage accepted per group, the typed
// target version, the visibility gap). The operator carries them from the
// resource unchanged and never supplies one (K8).
type Confirmations struct {
	BackupConfirmed     bool
	AcceptedOutages     []string
	AcceptVisibilityGap bool
	TypedVersion        string
}

// Request starts a run.
type Request struct {
	TargetVersion string
	// ImageDigest is required: a tag alone is refused (A3).
	ImageDigest   string
	Revision      int64
	Confirmations Confirmations
	// ApprovedBy is the Kubernetes user who approved, from the managed fields
	// of the resource; it goes into the audit details (A4).
	ApprovedBy string
}

// MissingConfirmations returns what is missing from an approval, in words: the
// operator does not start while the list is not empty (K8, T35).
func MissingConfirmations(r Request) []string {
	var m []string
	c := r.Confirmations
	if !c.BackupConfirmed {
		m = append(m, "the confirmation that a backup exists and is restorable")
	}
	if len(c.AcceptedOutages) == 0 {
		m = append(m, "the outage accepted for each group")
	}
	if !c.AcceptVisibilityGap {
		m = append(m, "the visibility gap")
	}
	if c.TypedVersion != r.TargetVersion || c.TypedVersion == "" {
		m = append(m, "the target version typed by the administrator")
	}
	if !strings.HasPrefix(r.ImageDigest, "sha256:") || len(r.ImageDigest) != len("sha256:")+64 {
		m = append(m, "the digest of the target image")
	}
	if r.ApprovedBy == "" {
		m = append(m, "the name of the user who approved")
	}
	return m
}

// Run is the status of phase 19's run as the operator reads it.
type Run struct {
	// Phase is the run's own state: running, paused, cancelled, failed, done.
	Phase string
	// AwaitingServer is non-empty only while the step "Await image" of that
	// server is running (A3); it is published only from the step at which the
	// cluster state is mixed.
	AwaitingServer string
	// Attempt and ExpectedRevision come with AwaitingServer: the attempt number
	// and the pod's controller-revision-hash that the run expects.
	Attempt          int64
	ExpectedRevision string
}

// Run phases.
const (
	PhaseRunning   = "running"
	PhasePaused    = "paused"
	PhaseCancelled = "cancelled"
	PhaseFailed    = "failed"
	PhaseDone      = "done"
)

// Driver is what the operator needs from phase 19.
type Driver interface {
	// Supported reports whether the image variant is offered for this cluster:
	// every server reports packaging image and orchestrator kubernetes (A1).
	Supported(ctx context.Context) (bool, error)
	// Preflight runs the preflight of the run and returns the reasons it
	// stops for; empty means it passes.
	Preflight(ctx context.Context, r Request) ([]string, error)
	// Start starts the run with driver "operator" (A1) and returns its id.
	Start(ctx context.Context, r Request) (string, error)
	// Status reads the run.
	Status(ctx context.Context, runID string) (Run, error)
}

// Unsupported is the driver of a cluster without phase 19's image variant:
// the operator ships without upgrades and says so (R-P21-4, design 15.3).
type Unsupported struct{}

// Supported always says no.
func (Unsupported) Supported(context.Context) (bool, error) { return false, nil }

// Preflight fails with ErrUnsupported.
func (Unsupported) Preflight(context.Context, Request) ([]string, error) {
	return nil, ErrUnsupported
}

// Start fails with ErrUnsupported.
func (Unsupported) Start(context.Context, Request) (string, error) { return "", ErrUnsupported }

// Status fails with ErrUnsupported.
func (Unsupported) Status(context.Context, string) (Run, error) { return Run{}, ErrUnsupported }

// PodRef is what the operator knows of the pod it may delete.
type PodRef struct {
	Name string
	UID  string
	// RevisionHash is the pod's controller-revision-hash label.
	RevisionHash string
	// Terminating is true when the pod has a deletion timestamp.
	Terminating bool
}

// Seen is what the operator read from the run when it decided: the guard reads
// the run again just before the delete and compares.
type Seen struct {
	Server           string
	Attempt          int64
	ExpectedRevision string
	PodUID           string
}

// MayDeletePod is the guard of design 15.2 step 5. It says whether the operator
// may delete the pod that the run names, and why not. The conditions are: (a)
// the run's status says the step is running and not paused, cancelled or
// failed; (b) the attempt number and the expected revision equal what the
// operator saw when it read them again just before the delete; (c) the pod's UID
// is the one it read; (d) the pod's controller-revision-hash differs from the
// StatefulSet's update revision (the pod has not been replaced yet). A pod
// that is already terminating is never deleted again, and the operator never
// force-deletes. A stale read, an informer lag or a restart of the operator at
// any point cannot make a second delete pass.
func MayDeletePod(run Run, seen Seen, pod PodRef, updateRevision string) (bool, string) {
	switch {
	case run.Phase != PhaseRunning:
		return false, "the run is " + run.Phase + ", not running"
	case run.AwaitingServer == "":
		return false, "the run awaits no server"
	case run.AwaitingServer != seen.Server || pod.Name == "" || !strings.HasPrefix(run.AwaitingServer, pod.Name+"."):
		return false, "the pod is not the server that the run awaits"
	case run.Attempt != seen.Attempt:
		return false, "the attempt of the run changed since it was read"
	case run.ExpectedRevision != seen.ExpectedRevision:
		return false, "the revision that the run expects changed since it was read"
	case updateRevision == "":
		return false, "the StatefulSet has no update revision"
	case run.ExpectedRevision != updateRevision:
		return false, "the run expects another revision than the StatefulSet's update revision"
	case pod.UID == "" || pod.UID != seen.PodUID:
		return false, "the pod is not the one that was read (its UID changed)"
	case pod.Terminating:
		return false, "the pod is already terminating"
	case pod.RevisionHash == updateRevision:
		return false, "the pod already runs the new revision"
	}
	return true, ""
}
