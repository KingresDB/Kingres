// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/supervise"
)

// startSupervisor starts the supervisor of the primary instances of this server: a postmaster that ended without a shutdown (SIGKILL, the out-of-memory
// killer) is started again, as long as the lease of its group is held (internal/supervise). It runs on a server without an internal API as well: there is
// no lease then, and a primary that crashed must run again all the same.
func startSupervisor(d *haDeps) error {
	if !d.Svc.Enabled() {
		return nil
	}
	mgr := d.Svc.Manager()
	s := &supervise.Supervisor{Log: d.Log, P: supervise.Ports{
		Primaries: func() []supervise.Primary {
			var out []supervise.Primary
			for _, li := range d.Svc.WritableInstances() {
				if li.Unfinished {
					continue
				}
				out = append(out, supervise.Primary{ID: li.ID, Group: li.Role.Group})
			}
			return out
		},
		Crashed: mgr.Crashed,
		Running: mgr.Running,
		// With a lease manager the start goes through it: it is ordered against a fence, and an instance that comes up while the lease ends is stopped again.
		// A group that is not known cannot be looked at by the lease manager nor by the start gate, so it is not started at all (Allowed).
		Start: func(ctx context.Context, p supervise.Primary) error {
			if d.LeaseMgr == nil {
				return mgr.Start(ctx, p.ID)
			}
			if p.Group < 0 {
				return fmt.Errorf("%w: the shard group of the instance is not known", instance.ErrLeaseRequired)
			}
			return d.LeaseMgr.StartIfHeld(ctx, p.Group, func(ctx context.Context) error { return mgr.Start(ctx, p.ID) })
		},
		// A group whose lease is enforced (it has a standby) is started only while this server holds the lease: without it the group may be moving to
		// another server, and the lease manager decides what runs. A group without a standby is started whatever the lease says. With a lease manager, an
		// instance whose group is not known yet (a role file not read, a port of another group) waits until it is attributed.
		Allowed: func(group int32) bool {
			if d.Fault.FailoverInjection("supervise:hold") == "pause" {
				return false // a test holds the restart back to see what the cluster reports while the primary is down
			}
			if d.LeaseMgr == nil {
				return true
			}
			if group < 0 {
				return false
			}
			enforced := d.Fault.ForceEnforce() || d.Registry.Standbys().HasStandby(group)
			return !enforced || d.LeaseMgr.Holds(group)
		},
		Refused: func(err error) bool {
			return errors.Is(err, instance.ErrLeaseRequired) || errors.Is(err, instance.ErrServiceStopping) || errors.Is(err, instance.ErrRestoring) ||
				errors.Is(err, instance.ErrWalMoveInProgress)
		},
	}}
	d.Supervisor = s
	d.WG.Add(1)
	go func() { defer d.WG.Done(); s.Run(d.BG) }()
	return nil
}
