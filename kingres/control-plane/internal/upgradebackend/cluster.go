// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// Preflighter reads the checks for a version (Planner).
type Preflighter interface {
	Preflight(ctx context.Context, version, driver string) (upgradesvc.Preflight, error)
}

// Cluster is the clusterupgrade.Cluster of a build with a backend. It owns the order and the idempotence of what a step asks and where each fact lives (the repository for the
// state, the pause request and the record of the routing settings; the helpers for the installs; the store for the files); the changes that the rest of kingresd already
// knows how to make go through the Operator, and the readings through the Observer.
type Cluster struct {
	Repo    upgradesvc.Repo
	Store   *upgradestore.Store
	Members Members
	Obs     Observer
	Op      Operator
	Peers   upgradepeer.Remote
	Plan    Preflighter
	Keys    func(ctx context.Context) ([]upgradestore.Key, error)
}

var _ clusterupgrade.Cluster = (*Cluster)(nil)

func runOf(ctx context.Context) (clusterupgrade.Input, error) {
	in, ok := clusterupgrade.InputFrom(ctx)
	if !ok {
		return in, errors.New("the call does not belong to a run of the upgrade")
	}
	return in, nil
}

func (c *Cluster) ref(ctx context.Context, version string) (upgradepeer.ReleaseRef, error) {
	major, err := c.Members.Major(ctx)
	return upgradepeer.ReleaseRef{Version: version, Major: major}, err
}

func (c *Cluster) release(ctx context.Context, version string) (Release, error) {
	ref, err := c.ref(ctx, version)
	if err != nil {
		return Release{}, err
	}
	var keys []upgradestore.Key
	if c.Keys != nil {
		if keys, err = c.Keys(ctx); err != nil {
			return Release{}, err
		}
	}
	return LoadRelease(c.Store, keys, ref.Version, ref.Major)
}

// Preflight evaluates the checks and adds what the administrator had to accept at the start: a group without a synchronous standby whose outage was not accepted, and a
// database in an atomic visibility mode when the gap was not accepted. The first step of the run is authoritative, so it asks again what the start asked.
func (c *Cluster) Preflight(ctx context.Context, in clusterupgrade.Input) ([]clusterupgrade.Check, error) {
	pf, err := c.Plan.Preflight(ctx, in.Version, driverOf(in))
	if err != nil {
		return nil, err
	}
	var out []clusterupgrade.Check
	for _, k := range pf.Checks {
		out = append(out, clusterupgrade.Check{ID: k.ID, Status: k.Status, Reason: k.Reason})
	}
	accepted := map[int64]bool{}
	for _, g := range in.AcceptOutageGroups {
		accepted[g] = true
	}
	var un []string
	for _, g := range pf.Groups {
		if !g.SynchronousStandby && !accepted[g.GroupID] {
			un = append(un, fmt.Sprint(g.GroupID))
		}
	}
	if len(un) > 0 {
		out = append(out, clusterupgrade.Check{ID: "P9", Status: clusterupgrade.CheckBlocked,
			Reason: "group(s) " + strings.Join(un, ", ") + " have no synchronous standby and their outage was not accepted at the start"})
	}
	if len(pf.VisibilityDatabases) > 0 && !in.AcceptVisibilityGap {
		out = append(out, clusterupgrade.Check{ID: "P13", Status: clusterupgrade.CheckBlocked,
			Reason: "databases in an atomic visibility mode: " + strings.Join(pf.VisibilityDatabases, ", ") + "; the gap was not accepted at the start"})
	}
	return out, nil
}

// RecordStart writes the audit event of the start, once.
func (c *Cluster) RecordStart(ctx context.Context, taskID int64, in clusterupgrade.Input) error {
	return c.Op.RecordStart(ctx, taskID, in)
}

// Verify has the helper of the server verify its set; the files that are not on the server (its store was cleaned since the fetch) are sent first.
func (c *Cluster) Verify(ctx context.Context, s clusterupgrade.Server) error {
	in, err := runOf(ctx)
	if err != nil {
		return err
	}
	rel, err := c.release(ctx, in.Version)
	if err != nil {
		return err
	}
	return DistributeAndVerify(ctx, c.Store, c.Peers, rel, s.ID, s.Files)
}

// RestorePoint writes the restore point.
func (c *Cluster) RestorePoint(ctx context.Context) error { return c.Op.RestorePoint(ctx) }

// SwitchRoutingOff records the values of the routing settings of the release once, outside the task, and then sets them off. A second call finds the record and sets off again,
// which changes nothing. The visibility modes go off in the same step when the start accepted the gap.
func (c *Cluster) SwitchRoutingOff(ctx context.Context, in clusterupgrade.Input) error {
	rel, err := c.release(ctx, in.Version)
	if err != nil {
		return err
	}
	names := append([]string(nil), rel.Manifest.RoutingSettings...)
	sort.Strings(names)
	if len(names) > 0 {
		have, err := c.Repo.RoutingRecord(ctx)
		if err != nil {
			return err
		}
		var fresh []string // the names that no run has recorded yet: a setting that a later release added to the list is recorded beside the others
		for _, n := range names {
			if _, there := have[n]; !there {
				fresh = append(fresh, n)
			}
		}
		if len(fresh) > 0 {
			old, err := c.Op.ReadSettings(ctx, fresh)
			if err != nil {
				return fmt.Errorf("the routing settings cannot be read: %w", err)
			}
			if _, err := c.Repo.RecordRouting(ctx, old); err != nil {
				return err
			}
		}
		off := map[string]string{}
		for _, n := range names {
			off[n] = "off"
		}
		if err := c.Op.WriteSettings(ctx, off); err != nil {
			return fmt.Errorf("the routing settings cannot be switched off: %w", err)
		}
	}
	if in.AcceptVisibilityGap {
		if err := c.Op.SwitchVisibilityOff(ctx); err != nil {
			return fmt.Errorf("the atomic visibility modes cannot be switched off: %w", err)
		}
	}
	return nil
}

// InstallStatus asks the helper of the server for the state of an install key.
func (c *Cluster) InstallStatus(ctx context.Context, s clusterupgrade.Server, key string) (string, error) {
	st, err := c.Peers.Status(ctx, s.ID, nil, key)
	if err != nil {
		return "", err
	}
	if !st.HelperPresent {
		return "", fmt.Errorf("the helper of server %s does not answer", s.ID)
	}
	// what the helper says of a key that it has no record of is "unknown", and of an install that left its marker without a record of the key is "install-interrupted"
	// (found by the first run of the whole upgrade on a cluster: the first install failed on "unknown")
	switch st.State {
	case "unknown":
		return clusterupgrade.InstallUnknown, nil
	case "install-interrupted":
		return clusterupgrade.InstallInterrupted, nil
	case "", clusterupgrade.InstallRunning, clusterupgrade.InstallDone, clusterupgrade.InstallInterrupted, clusterupgrade.InstallFailed:
		return st.State, nil
	}
	return "", fmt.Errorf("the helper of server %s reports an install state that is not known: %q", s.ID, st.State)
}

// MarkMixed sets the state of the cluster to mixed with the target.
func (c *Cluster) MarkMixed(ctx context.Context, target string) error {
	return c.Repo.SetMixed(ctx, target)
}

// Install asks the helper of the server to install its set under the key.
func (c *Cluster) Install(ctx context.Context, s clusterupgrade.Server, key string) error {
	in, err := runOf(ctx)
	if err != nil {
		return err
	}
	ref, err := c.ref(ctx, in.Version)
	if err != nil {
		return err
	}
	_, err = c.Peers.Install(ctx, s.ID, upgradepeer.SetRequest{ReleaseRef: ref, Names: s.Files, RequestKey: key})
	return err
}

// PauseRequested and ClearPauseRequest are the flag in the repository.
func (c *Cluster) PauseRequested(ctx context.Context) (bool, error) { return c.Repo.PausePending(ctx) }
func (c *Cluster) ClearPauseRequest(ctx context.Context) error      { return c.Repo.ClearPause(ctx) }

// LeaderServer returns the server that holds the manager leader now.
func (c *Cluster) LeaderServer(ctx context.Context) (string, error) { return c.Members.Leader(ctx) }

// Observe reads the health of one server directly.
func (c *Cluster) Observe(ctx context.Context, s clusterupgrade.Server) (clusterupgrade.Health, error) {
	in, err := runOf(ctx)
	if err != nil {
		return clusterupgrade.Health{}, err
	}
	return c.Obs.Health(ctx, s.ID, in.Version)
}

// MigrateSystem migrates the system database on the current primary of group 0.
func (c *Cluster) MigrateSystem(ctx context.Context) (int, error) { return c.Op.MigrateSystem(ctx) }

// UpdateExtensions runs ALTER EXTENSION ... UPDATE everywhere.
func (c *Cluster) UpdateExtensions(ctx context.Context, in clusterupgrade.Input) error {
	return c.Op.UpdateExtensions(ctx, in)
}

// RestoreRouting sets the recorded values back and clears the record. The write is idempotent, so a crash between the write and the clear repeats harmlessly; with no record
// there is nothing to restore.
func (c *Cluster) RestoreRouting(ctx context.Context) error {
	rec, err := c.Repo.RoutingRecord(ctx)
	if err != nil {
		return err
	}
	if len(rec) == 0 {
		return nil
	}
	if err := c.Op.WriteSettings(ctx, rec); err != nil {
		return fmt.Errorf("the routing settings cannot be set back: %w", err)
	}
	return c.Repo.ClearRoutingRecord(ctx)
}

// RestoreVisibility restores the recorded visibility modes. A mode that cannot be restored does not fail the run: the operation keeps it recorded and raises its alert.
func (c *Cluster) RestoreVisibility(ctx context.Context) error {
	_, err := c.Op.RestoreVisibility(ctx)
	return err
}

// PrimariesDisplaced and RestorePrimaries are the operation of the replication code.
func (c *Cluster) PrimariesDisplaced(ctx context.Context) (bool, error) {
	return c.Op.PrimariesDisplaced(ctx)
}
func (c *Cluster) RestorePrimaries(ctx context.Context) error { return c.Op.RestorePrimaries(ctx) }

// FinalCheck reads the whole cluster directly.
func (c *Cluster) FinalCheck(ctx context.Context, in clusterupgrade.Input) error {
	return c.Obs.FinalCheck(ctx, in)
}

// ClearMixed sets the state of the cluster back to none.
func (c *Cluster) ClearMixed(ctx context.Context) error { return c.Repo.ClearState(ctx) }

// CleanStore deletes the files of the release from the store of the leader. (The files on the other servers stay until their own janitors take them; see the design.)
func (c *Cluster) CleanStore(ctx context.Context) error {
	in, err := runOf(ctx)
	if err != nil {
		return err
	}
	ref, err := c.ref(ctx, in.Version)
	if err != nil {
		return err
	}
	err = c.Store.Delete(ref.Version, ref.Major)
	if errors.Is(err, upgradestore.ErrHeld) {
		return nil // another task holds it; the janitor takes it later
	}
	return err
}

// Abandon is what the engine calls when a run ends in failure or is cancelled before the point of no return: when no server was installed yet (the state is none) the routing
// settings that the run switched off are set back, so that a cancel before the first install leaves the cluster as it was. In the state mixed they stay off: the run is to be
// finished or cancelled by the administrator, and a new run restores them.
func (c *Cluster) Abandon(ctx context.Context) error {
	st, _, err := c.Repo.State(ctx)
	if err != nil {
		return err
	}
	if st != "none" {
		return nil
	}
	return c.RestoreRouting(ctx)
}

// driverOf is the driver the first step of a run asks the preflight about: an image run was started by the operator, a package run by the console or the command line.
func driverOf(in clusterupgrade.Input) string {
	if in.IsImage() {
		return upgradesvc.DriverOperator
	}
	return upgradesvc.DriverConsole
}
