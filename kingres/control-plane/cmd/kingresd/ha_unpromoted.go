// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"path/filepath"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover/journal"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// unpromotedDirs is the server as lease.Manager.RevertUnpromoted sees it.
type unpromotedDirs struct{ d *haDeps }

func (u unpromotedDirs) Unpromoted() []lease.Unpromoted {
	var out []lease.Unpromoted
	for _, li := range u.d.Svc.LocalInstances() {
		if li.Unpromoted() && !li.Unfinished && li.Role.Group != instance.GroupUnknown {
			out = append(out, lease.Unpromoted{ID: li.ID, Group: li.Role.Group})
		}
	}
	return out
}

// Busy: the bootstrap of the map group promotes without an adoption in the lease manager between a restart of kingresd and its resume. A
// journal that cannot be read counts as busy.
func (u unpromotedDirs) Busy(group int32) bool {
	if group != 0 {
		return false
	}
	js, err := journal.Open(filepath.Join(u.d.Cfg.DataDir, "failover"))
	return err != nil || js.Active()
}

func (u unpromotedDirs) Lock(ctx context.Context) (func(), error) {
	if u.d.Standby == nil {
		return func() {}, nil
	}
	return u.d.Standby.agent.LockLifecycle(ctx)
}

func (u unpromotedDirs) Running(ctx context.Context, id int) (bool, error) {
	return u.d.Svc.Manager().Running(ctx, id)
}
func (u unpromotedDirs) Stop(ctx context.Context, id int) error {
	return u.d.Svc.Manager().Stop(ctx, id)
}
func (u unpromotedDirs) StandbySignal(id int) bool { return u.d.Svc.Manager().StandbySignal(id) }
func (u unpromotedDirs) Start(ctx context.Context, id int) error {
	return u.d.Svc.Manager().Start(ctx, id)
}

func (u unpromotedDirs) MakeStandby(id int) error {
	role, _, err := u.d.Svc.Manager().RoleOf(id)
	if err != nil {
		return err
	}
	role.Role, role.Epoch = instance.RoleStandby, 0
	return u.d.Svc.Manager().WriteRole(id, role)
}
