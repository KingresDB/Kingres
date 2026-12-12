// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The refresh of the addresses of peers (design K21-C3, kubernetes-phase21.md
// K3 and k21-c3-peer-address-refresh.md). ApplyTrust resolves the names of the
// peers once, when a membership task runs; where a pod that is rebuilt gets a new
// address (Kubernetes), nothing else would ever look again, and the rules of the
// instances would list addresses that belong to nobody. This loop resolves the
// names that the instance already trusts and rewrites the node rules when the
// addresses changed. It is off unless kingresd is told it runs on Kubernetes
// (configuration: orchestrator, peer-address-refresh).

// resolver resolves a server name to the networks its connections come from.
type resolver func(ctx context.Context, host string) ([]string, error)

// refreshPlan returns the trust that results from old when the names in resolved
// have the addresses given. A peer that is not in resolved (its name did not
// resolve) keeps the addresses recorded for it: a pod that is being rescheduled
// must not make the others lose theirs. changed names the peers whose networks
// differ as sets.
func refreshPlan(old instance.NodeTrust, resolved map[string][]string) (next instance.NodeTrust, changed []string) {
	next.Peers = make([]instance.NodePeer, 0, len(old.Peers))
	for _, p := range old.Peers {
		cidrs, ok := resolved[p.ServerID]
		if !ok || len(cidrs) == 0 || instance.SameCIDRs(cidrs, p.CIDRs) {
			next.Peers = append(next.Peers, p)
			continue
		}
		next.Peers = append(next.Peers, instance.NodePeer{ServerID: p.ServerID, CIDRs: cidrs, Roles: p.Roles})
		changed = append(changed, p.ServerID)
	}
	return next, changed
}

// resolveEach resolves every name on its own, each within the timeout: a name
// that does not resolve is left out and costs the others nothing.
func resolveEach(ctx context.Context, hosts []string, resolve resolver, timeout time.Duration) map[string][]string {
	out := map[string][]string{}
	for _, h := range hosts {
		hctx, cancel := context.WithTimeout(ctx, timeout)
		cidrs, err := resolve(hctx, h)
		cancel()
		if err == nil && len(cidrs) > 0 {
			out[h] = cidrs
		}
	}
	return out
}

// trustedHosts lists the names of the recorded trust of the given instances.
func trustedHosts(st interface {
	Trust(id int) (instance.NodeTrust, error)
}, ids []int) []string {
	seen := map[string]bool{}
	var hosts []string
	for _, id := range ids {
		t, err := st.Trust(id)
		if err != nil {
			continue
		}
		for _, p := range t.Peers {
			if !seen[p.ServerID] {
				seen[p.ServerID] = true
				hosts = append(hosts, p.ServerID)
			}
		}
	}
	sort.Strings(hosts)
	return hosts
}

// RefreshPeerAddresses resolves the names of the recorded trust again and, where
// the addresses changed, rewrites the node rules of the writable instances and
// reloads them (never restarts them). The lookups are made before the lock is
// taken; the comparison and the write are under the lock of ApplyTrust, so a
// membership task that applies the trust at the same time is not raced. It
// returns the number of peers whose addresses changed.
func (s *Service) RefreshPeerAddresses(ctx context.Context) (int, error) {
	if !s.Enabled() || !s.mgr.Exists(NodeID) {
		return 0, nil
	}
	ids := s.ruleIDs()
	hosts := trustedHosts(s.mgr, ids)
	if len(hosts) == 0 {
		s.trustMu.Lock()
		defer s.trustMu.Unlock()
		return 0, reloadIfPending(ctx, s.mgr, ids, s.reloadAll)
	}
	resolve := s.resolve
	if resolve == nil {
		resolve = resolveCIDRs
	}
	resolved := resolveEach(ctx, hosts, resolve, 3*time.Second)

	s.trustMu.Lock()
	defer s.trustMu.Unlock()
	changedPeers, err := refreshInstances(ctx, s.mgr, ids, resolved, s.reloadAll)
	if err != nil {
		return len(changedPeers), err
	}
	if s.log != nil {
		for c := range changedPeers {
			// The server id and the number of addresses; the addresses are not logged.
			s.log.Info("the addresses of a peer changed; the node rules were rewritten", "server", c, "addresses", len(resolved[c]))
		}
	}
	return len(changedPeers), nil
}

// TrustedPeers lists the server ids of the recorded trust: the peers that a
// starting server tells to refresh.
func (s *Service) TrustedPeers() []string {
	if !s.Enabled() || !s.mgr.Exists(NodeID) {
		return nil
	}
	return trustedHosts(s.mgr, s.ruleIDs())
}

// RunPeerRefresh refreshes every interval until ctx ends; trigger starts a pass
// at once (a peer told us that it restarted). It is the loop of K21-C3.
func (s *Service) RunPeerRefresh(ctx context.Context, every time.Duration, trigger <-chan struct{}, log *slog.Logger) {
	runPeerRefresh(ctx, every, trigger, minRefreshGap, func(ctx context.Context) error {
		_, err := s.RefreshPeerAddresses(ctx)
		return err
	}, log)
}

// minRefreshGap is the least time between the start of two passes: any member of the cluster may
// send the trigger, and a flood of them must not keep the server resolving names all the time. A
// trigger that comes early waits for the gap (the triggers that arrive meanwhile are one, the
// channel holds one), so no restart of a peer is missed.
const minRefreshGap = time.Second

func runPeerRefresh(ctx context.Context, every time.Duration, trigger <-chan struct{}, gap time.Duration, pass func(context.Context) error, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	var last time.Time
	for {
		if wait := gap - time.Since(last); !last.IsZero() && wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		last = time.Now()
		if err := pass(ctx); err != nil && ctx.Err() == nil && log != nil {
			log.Warn("refreshing the addresses of the peers", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-trigger:
		}
	}
}

// reloadIfPending reloads the instances when any of them has a rewritten pg_hba.conf that was
// not reloaded (a marker on disk, so that a failure of the reload, of another instance, or a
// kill of kingresd does not lose it), and clears the markers when the reload went through.
// The caller holds trustMu.
func reloadIfPending(ctx context.Context, st nodeStore, ids []int, reload func(context.Context) error) error {
	var pending []int
	for _, id := range ids {
		if st.HBAReloadPending(id) {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	if err := reload(ctx); err != nil {
		return err
	}
	for _, id := range pending {
		if err := st.SetHBAReloadPending(id, false); err != nil {
			return err
		}
	}
	return nil
}

// nodeStore is what the refresh needs of the instance manager.
type nodeStore interface {
	Trust(id int) (instance.NodeTrust, error)
	ReplaceNodeTrust(id int, next instance.NodeTrust) (bool, error)
	HBAReloadPending(id int) bool
	SetHBAReloadPending(id int, pending bool) error
}

// refreshInstances rewrites the node rules of every instance whose peers moved and reloads. Every
// instance is tried even when one fails; a file that was rewritten is marked, on disk, as not
// reloaded, and the reload below (or the one of a later pass, after a failed reload, a failure
// on a later instance or a kill) is made for it in any case.
func refreshInstances(ctx context.Context, st nodeStore, ids []int, resolved map[string][]string, reload func(context.Context) error) (map[string]bool, error) {
	changedPeers := map[string]bool{}
	var errs []error
	for _, id := range ids {
		old, err := st.Trust(id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		next, changed := refreshPlan(old, resolved)
		if len(changed) == 0 {
			continue
		}
		if _, err := st.ReplaceNodeTrust(id, next); err != nil {
			errs = append(errs, err)
			continue
		}
		for _, c := range changed {
			changedPeers[c] = true
		}
	}
	if err := reloadIfPending(ctx, st, ids, reload); err != nil {
		errs = append(errs, err)
	}
	return changedPeers, errors.Join(errs...)
}
