// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
)

// leaseView is the lease of a group as the answering server knows it: held or
// lost by this server when it runs the group's primary, granted by this server
// to another holder otherwise. Nil when the server knows nothing about the group.
func leaseView(reg *ha.Registry, group int32) *api.GroupLease {
	return leaseFrom(reg.Leases().Info(), group)
}

// leaseFrom is leaseView over the records already read.
func leaseFrom(infos []ha.LeaseInfo, group int32) *api.GroupLease {
	for _, li := range infos {
		if li.Group != group {
			continue
		}
		l := &api.GroupLease{State: li.State, Enforced: li.Enforced}
		if li.State != "none" && li.Holder != "" {
			h := li.Holder
			l.Holder = &h
		}
		if li.State == "held" || li.State == "granted" {
			ms := li.RemainingMillis
			l.RemainingMillis = &ms
		}
		return l
	}
	return nil
}

// leaseBound is how long the answer of the server that runs a primary is waited for.
const leaseBound = 2 * time.Second

// leaseViews gives the lease of every group for the topology. State and holder are what this server knows (leaseView); Enforced is what the
// server that runs the primary of the group knows, and EnforcedBy names that server (issue 81: a server used to report only its own groups as
// enforced, so the answer depended on where the console was opened). The primary's servers are asked once each, in parallel, over the internal
// API; a server that is silent (dead or suspect), cannot be reached or does not know the group leaves EnforcedBy null and Enforced false.
func (s *Store) leaseViews(ctx context.Context, cat *catalog, groupIDs []int32, silent map[string]bool) map[int32]*api.GroupLease {
	out := make(map[int32]*api.GroupLease, len(groupIDs))
	self, ask := s.opts.HA.PeerLeases()
	local := s.opts.HA.Leases().Info()
	primaryOf := map[int32]string{}
	remote := map[string]bool{}
	for _, g := range groupIDs {
		out[g] = leaseFrom(local, g)
		pr, ok := cat.activePrimary(g)
		if !ok {
			continue
		}
		srv := cat.byNode[pr.ID].ID
		primaryOf[g] = srv
		if srv != self && ask != nil && !silent[srv] {
			remote[srv] = true
		}
	}
	answers := map[string][]ha.LeaseInfo{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for srv := range remote {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, leaseBound)
			defer cancel()
			if infos, err := ask(cctx, srv); err == nil {
				mu.Lock()
				answers[srv] = infos
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for g, l := range out {
		if l == nil {
			continue
		}
		srv, ok := primaryOf[g]
		if !ok || self == "" {
			continue
		}
		var infos []ha.LeaseInfo
		switch {
		case srv == self:
			infos = local
		default:
			infos = answers[srv]
		}
		if li, known := enforcementOf(infos, g, srv); known {
			l.Enforced = li.Enforced
			l.OldPrimaryRefused, l.OldPrimaryWaitsFor = &li.Protected, li.ProtectionWaitsFor
			by := srv
			l.EnforcedBy = &by
		} else {
			l.Enforced = false
		}
	}
	return out
}

// enforcementOf reads from the lease records of server srv whether the lease of the group is enforced there. Only a record the server keeps
// for the group it runs (holder is the server itself, state not granted) tells it: a record of a lease granted to another server says nothing.
func enforcementOf(infos []ha.LeaseInfo, group int32, srv string) (ha.LeaseInfo, bool) {
	for _, li := range infos {
		if li.Group == group && li.Holder == srv && li.State != "granted" {
			return li, true
		}
	}
	return ha.LeaseInfo{}, false
}
