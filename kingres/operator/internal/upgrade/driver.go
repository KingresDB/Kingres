// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgrade is the interface between the operator and the image run of the upgrade of kingresd (design kubernetes-upgrade-image-run.md; requirements A1 to A4 of
// kubernetes-phase21.md section 15.1). kingresd owns the run: the order of the servers, the preflight, the pause and the resume, the migration, the extensions and the final
// check. The operator only starts the run after a person approved it, and deletes the pod that the run says it waits for. It never chooses the order, never decides the run's Wait step,
// never pauses, resumes or cancels the run, and never answers a confirmation.
//
// This package holds the types of the conversation, the pure guards (what is missing from an approval, when a pod may be deleted), the REST driver over the closed table of
// operations, an implementation that says that the upgrade is unsupported (a cluster that has no image run) and a test double.
package upgrade

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrUnsupported is returned when the cluster has no image run: not every server reports packaging image and orchestrator kubernetes, or the running kingresd is a version that
// has no image run (the step into the first version that has it is the manual procedure).
var ErrUnsupported = errors.New("the upgrade of a container cluster is not supported by this cluster or by this version of kingresd")

// Reasons of Capability when the image run is not offered. NoImageRun: a server runs a version of kingresd that has no image run. NotAllImage: a server does not run from the image or
// does not report orchestrator kubernetes. NoImageVariant is the reason of the driver that is not connected at all.
const (
	ReasonNoImageRun     = "NoImageRun"
	ReasonNotAllImage    = "NotAllImage"
	ReasonNoImageVariant = "NoImageVariant"
)

// Confirmations are the person's confirmations of the start request (A4: the backup exists and is restorable, the outage accepted per group, the typed target version, the
// visibility gap). The operator carries them from the resource unchanged and never supplies one (K8).
type Confirmations struct {
	BackupConfirmed     bool
	AcceptedOutages     []string
	AcceptVisibilityGap bool
	TypedVersion        string
}

// OutageGroups reads the accepted groups as the numbers of the contract. A value that is not a number is an error that names it.
func (c Confirmations) OutageGroups() ([]int64, error) {
	out := make([]int64, 0, len(c.AcceptedOutages))
	for _, g := range c.AcceptedOutages {
		n, err := strconv.ParseInt(strings.TrimSpace(g), 10, 64)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("update.approve.acceptedOutages has %q, which is not the number of a group", g)
		}
		out = append(out, n)
	}
	return out, nil
}

// Request starts a run.
type Request struct {
	TargetVersion string
	// ImageDigest is required: a tag alone is refused (A3).
	ImageDigest   string
	Revision      int64
	Confirmations Confirmations
	// ApprovedBy is the Kubernetes user who approved, from the managed fields of the resource; it goes into the audit details (A4).
	ApprovedBy string
}

// MissingConfirmations returns what is missing from an approval, in words: the operator does not start while the list is not empty (K8, T35). The outage of a group and the gap
// of atomic visibility are not here: whether any is needed is a fact of the preflight (Preflight.Needs), and kingresd refuses a start that lacks one.
func MissingConfirmations(r Request) []string {
	var m []string
	c := r.Confirmations
	if !c.BackupConfirmed {
		m = append(m, "the confirmation that a backup exists and is restorable")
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

// Check is one line of the preflight of kingresd.
type Check struct {
	ID, Status, Reason string
}

// Preflight is the preflight of kingresd for the target, as the operator reads it.
type Preflight struct {
	// Startable is true when no check is blocked.
	Startable bool
	Checks    []Check
	// GroupsWithoutStandby are the groups whose restart is an outage (no synchronous standby): each must be accepted in the approval.
	GroupsWithoutStandby []int64
	// VisibilityDatabases are the databases in an atomic visibility mode above off: the gap must be accepted.
	VisibilityDatabases []string
}

// Blocked lists the blocked checks as "P4: reason".
func (p Preflight) Blocked() []string {
	var out []string
	for _, c := range p.Checks {
		if c.Status == "blocked" {
			out = append(out, c.ID+": "+c.Reason)
		}
	}
	return out
}

// Needs says what the approval lacks of what this preflight asks for: the outage of each group without a synchronous standby, and the visibility gap. The operator does not supply
// any of them.
func (p Preflight) Needs(c Confirmations) []string {
	accepted := map[int64]bool{}
	if gs, err := c.OutageGroups(); err == nil {
		for _, g := range gs {
			accepted[g] = true
		}
	}
	var un []string
	for _, g := range p.GroupsWithoutStandby {
		if !accepted[g] {
			un = append(un, strconv.FormatInt(g, 10))
		}
	}
	var out []string
	if len(un) > 0 {
		out = append(out, "the outage of group(s) "+strings.Join(un, ", ")+" in update.approve.acceptedOutages (they have no synchronous standby, so the restart of their server is an outage)")
	}
	if len(p.VisibilityDatabases) > 0 && !c.AcceptVisibilityGap {
		dbs := append([]string(nil), p.VisibilityDatabases...)
		sort.Strings(dbs)
		out = append(out, "the visibility gap in update.approve.acceptVisibilityGap (atomic visibility is on for "+strings.Join(dbs, ", ")+")")
	}
	return out
}

// Awaiting is the server that the run waits for and the identity of this wait (it changes with every pause and every resume of the run).
type Awaiting struct {
	Server string
	Since  time.Time
}

// Run phases, from the task of the run.
const (
	PhaseRunning   = "running"
	PhasePaused    = "paused"
	PhaseCancelled = "cancelled"
	PhaseFailed    = "failed"
	PhaseDone      = "done"
)

// Run is the status of the run as the operator reads it.
type Run struct {
	// Phase is the run's own state: running (pending or running), paused, cancelled, failed or done.
	Phase string
	// Detail is the reason of a pause or of a failure, for the condition of the resource.
	Detail string
	// State is the state of the cluster: none, or mixed from the first await until the end.
	State string
	// Awaiting is non-empty only while the run waits for a server to run the new image.
	Awaiting *Awaiting
}

// Capability says whether the image run is offered for this cluster, and why not.
type Capability struct {
	Offered bool
	Reason  string
	Message string
}

// ReleaseState says whether the release of a version is in the store of the cluster, and whether the cluster may fetch it by itself.
type ReleaseState struct {
	Stored, Verified bool
	FetchEnabled     bool
}

// Driver is what the operator needs from kingresd's image run.
type Driver interface {
	// Capability reads whether the image run is offered for this cluster.
	Capability(ctx context.Context) (Capability, error)
	// Release reads the release of the version and the setting that allows a fetch.
	Release(ctx context.Context, version string) (ReleaseState, error)
	// Fetch asks the cluster to fetch the release (only when FetchEnabled is already true: the operator never changes the setting).
	Fetch(ctx context.Context, version string) error
	// Preflight runs the preflight of the run for the operator's start; it changes nothing.
	Preflight(ctx context.Context, version string) (Preflight, error)
	// Start starts the run with driver "operator" and returns the id of its task.
	Start(ctx context.Context, r Request) (int64, error)
	// Run reads the run: its phase from the task and what it awaits from the status.
	Run(ctx context.Context, runID int64) (Run, error)
	// CurrentRun returns the id and the target of the unfinished run of the cluster, 0 when there is none: a run that the operator did not start, or whose id it lost, is followed, not
	// started again.
	CurrentRun(ctx context.Context) (int64, string, error)
}

// Unsupported is the driver of a cluster without the image run: the operator says plainly that it does not upgrade it (R-P21-4, design 15.3).
type Unsupported struct{}

// Capability always says no.
func (Unsupported) Capability(context.Context) (Capability, error) {
	return Capability{Reason: ReasonNoImageVariant, Message: "the operator does not upgrade this cluster: use the manual procedure of the guide (docs/guide/kubernetes.md)"}, nil
}

// Release fails with ErrUnsupported.
func (Unsupported) Release(context.Context, string) (ReleaseState, error) {
	return ReleaseState{}, ErrUnsupported
}

// Fetch fails with ErrUnsupported.
func (Unsupported) Fetch(context.Context, string) error { return ErrUnsupported }

// Preflight fails with ErrUnsupported.
func (Unsupported) Preflight(context.Context, string) (Preflight, error) {
	return Preflight{}, ErrUnsupported
}

// Start fails with ErrUnsupported.
func (Unsupported) Start(context.Context, Request) (int64, error) { return 0, ErrUnsupported }

// Run fails with ErrUnsupported.
func (Unsupported) Run(context.Context, int64) (Run, error) { return Run{}, ErrUnsupported }

// CurrentRun fails with ErrUnsupported.
func (Unsupported) CurrentRun(context.Context) (int64, string, error) { return 0, "", ErrUnsupported }

// PodRef is what the operator knows of the pod it may delete.
type PodRef struct {
	Name string
	UID  string
	// RevisionHash is the pod's controller-revision-hash label.
	RevisionHash string
	// Terminating is true when the pod has a deletion timestamp.
	Terminating bool
}

// Seen is what the operator read from the run when it decided: the guard reads the run again just before the delete and compares.
type Seen struct {
	Server string
	Since  time.Time
	PodUID string
}

// PodOfServer returns the name of the pod of a server id (<pod>.<headless service>.<namespace>.svc), and false for an id that is not of that form.
func PodOfServer(server string) (string, bool) {
	name, rest, ok := strings.Cut(server, ".")
	if !ok || name == "" || rest == "" {
		return "", false
	}
	return name, true
}

// Decision is the input of the guard of the delete of a pod, read just before the delete.
type Decision struct {
	// Run is the run as read again just before the delete; Seen is what the first read of the decision saw.
	Run  Run
	Seen Seen
	Pod  PodRef
	// Released is the controller-revision-hash that the operator recorded when it released the template; UpdateRevision is the StatefulSet's own updateRevision now.
	Released, UpdateRevision string
	// OthersReady says that every pod other than Pod is Ready.
	OthersReady bool
}

// MayDeletePod is the guard of design 6.3. It says whether the operator may delete the pod that the run awaits, and why not. The conditions are: (a) the run is running and awaits the
// server of this pod; (b) the identity of the wait is the one the operator saw before it read again; (c) the pod is the one it read and is not terminating; (d) the pod has not been replaced
// (its revision is not the released one) and the StatefulSet's update revision is the released one; (e) every other pod is Ready. A pod that is already terminating is never deleted
// again, and the operator never force-deletes. A stale read, an informer lag or a restart of the operator at any point cannot make a second delete pass: the new pod has another UID and the
// released revision.
func MayDeletePod(d Decision) (bool, string) {
	run, seen, pod := d.Run, d.Seen, d.Pod
	switch {
	case run.Phase != PhaseRunning:
		return false, "the run is " + run.Phase + ", not running"
	case run.Awaiting == nil || run.Awaiting.Server == "":
		return false, "the run awaits no server"
	case run.Awaiting.Server != seen.Server:
		return false, "the server that the run awaits changed since it was read"
	case !run.Awaiting.Since.Equal(seen.Since):
		return false, "the run's wait changed since it was read (it was paused and resumed, or another began)"
	}
	name, ok := PodOfServer(run.Awaiting.Server)
	switch {
	case !ok || pod.Name == "" || pod.Name != name:
		return false, "the pod is not the server that the run awaits"
	case d.Released == "":
		return false, "the template was not released yet"
	case d.UpdateRevision != d.Released:
		return false, "the StatefulSet's update revision is not the one that the operator released"
	case pod.UID == "" || pod.UID != seen.PodUID:
		return false, "the pod is not the one that was read (its UID changed)"
	case pod.Terminating:
		return false, "the pod is already terminating"
	case pod.RevisionHash == d.Released:
		return false, "the pod already runs the new revision"
	case !d.OthersReady:
		return false, "another pod is not Ready"
	}
	return true, ""
}
