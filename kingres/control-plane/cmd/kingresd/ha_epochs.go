// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// epochMarkerName is the file below the data directory, outside the lease directory, that says this server has recorded grants with epochs:
// with it present, a missing grants file is a lost one and not that of an upgrade from 0.5.x (ADR 0091).
const epochMarkerName = "lease-epochs"

// roleEpoch is the epoch in the role file of this server's primary of the group (0: none).
func roleEpoch(svc *cluster.Service, group int32) int64 {
	li, ok := svc.PrimaryOf(group)
	if !ok {
		return 0
	}
	return li.Role.Epoch
}

// setRoleEpoch writes the epoch into the role file of this server's primary of the group.
func setRoleEpoch(svc *cluster.Service, group int32, epoch int64) error {
	li, ok := svc.PrimaryOf(group)
	if !ok {
		return fmt.Errorf("this server runs no primary of shard group %d", group)
	}
	role, _, err := svc.Manager().RoleOf(li.ID)
	if err != nil {
		return err
	}
	if !role.Writable() {
		return errors.New("the instance is not a primary any more")
	}
	role.Epoch = epoch
	return svc.Manager().WriteRole(li.ID, role)
}

// epochDirectories are the groups of which this server has a primary directory with an epoch.
func epochDirectories(svc *cluster.Service) []int32 {
	var out []int32
	for _, li := range svc.WritableInstances() {
		if li.ActsAsPrimary() && li.Role.Epoch > 0 && li.Role.Group != instance.GroupUnknown && !slices.Contains(out, li.Role.Group) {
			out = append(out, li.Role.Group)
		}
	}
	slices.Sort(out)
	return out
}

// epochPeers remembers which servers keep epochs (0.6.0 or later). The epoch rule is switched on for a group only when every member does: a
// server before 0.6.0 grants without looking at an epoch.
type epochPeers struct {
	self string
	// ask says whether the server keeps epochs.
	ask func(ctx context.Context, server string) (bool, error)

	mu      sync.Mutex
	capable map[string]bool
}

func newEpochPeers(self string, ask func(context.Context, string) (bool, error)) *epochPeers {
	return &epochPeers{self: self, ask: ask, capable: map[string]bool{}}
}

// all says whether every member is known to keep epochs. It asks nobody.
func (p *epochPeers) all(members []string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range members {
		if s != p.self && !p.capable[s] {
			return false
		}
	}
	return len(members) > 0
}

// missing names the members that are not known to keep epochs.
func (p *epochPeers) missing(members []string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, s := range members {
		if s != p.self && !p.capable[s] {
			out = append(out, s)
		}
	}
	return out
}

// look asks the members; a server that answers without epochs (it was rolled back) is forgotten, one that does not answer keeps what is
// known of it.
func (p *epochPeers) look(ctx context.Context, members []string) {
	for _, s := range members {
		if s == p.self {
			continue
		}
		if ok, err := p.ask(ctx, s); err == nil {
			p.mu.Lock()
			p.capable[s] = ok
			p.mu.Unlock()
		}
	}
}

// run looks again and again until the context ends.
func (p *epochPeers) run(ctx context.Context, every time.Duration, members func() []string, after func(context.Context), log *slog.Logger) {
	var warned time.Time
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.look(ctx, members())
			if m := p.missing(members()); len(m) > 0 && time.Since(warned) >= 10*time.Minute {
				warned = time.Now()
				log.Warn("an old primary that comes back is not yet refused for a group that has no epoch: these servers do not answer as 0.6.0 or newer", "servers", m)
			}
			after(ctx)
		}
	}
}

// leaseMarkerPath is where the epoch marker of this server is.
func leaseMarkerPath(dataDir string) string { return filepath.Join(dataDir, epochMarkerName) }

// epochKeeper is what a change of the members needs of the lease part of this server.
type epochKeeper struct {
	mgr     *lease.Manager
	grantor *lease.Grantor
}

func (k epochKeeper) Records(ctx context.Context, members []string) ([]lease.GroupRecord, error) {
	return k.mgr.Records(ctx, members)
}

func (k epochKeeper) Learn(records []lease.GroupRecord, members []string) error {
	return k.grantor.Learn(records, members)
}

func (k epochKeeper) Told() []string { return k.grantor.Told() }

func (k epochKeeper) Forget() error { return k.grantor.Forget() }

// voidEpochsAfterRollback runs at the start, before anything looks at an epoch: when the grants of this server were rewritten by a version
// without epochs, the primaries that version last gave this server the lease of lose their old epoch, and so start again as they would have
// there; a directory whose group that version gave to another server keeps it and is held (ADR 0091).
func voidEpochsAfterRollback(svc *cluster.Service, dataDir, self string, log *slog.Logger) error {
	holders, rolled, err := lease.RolledBack(filepath.Join(dataDir, leaseDirName), leaseMarkerPath(dataDir))
	if err != nil || !rolled {
		return err
	}
	log.Warn("this server ran a version without epochs after it had recorded some: the epochs from before are void")
	for _, li := range svc.WritableInstances() {
		if li.Role.Epoch > 0 && holders[li.Role.Group] == self {
			if err := svc.Manager().ForgetEpoch(li.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
