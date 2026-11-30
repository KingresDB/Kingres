// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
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
		next.Peers = append(next.Peers, instance.NodePeer{ServerID: p.ServerID, CIDRs: cidrs})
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
		return 0, nil
	}
	resolve := s.resolve
	if resolve == nil {
		resolve = resolveCIDRs
	}
	resolved := resolveEach(ctx, hosts, resolve, 3*time.Second)

	s.trustMu.Lock()
	defer s.trustMu.Unlock()
	changedPeers := map[string]bool{}
	wrote := false
	for _, id := range ids {
		old, err := s.mgr.Trust(id)
		if err != nil {
			return 0, err
		}
		next, changed := refreshPlan(old, resolved)
		if len(changed) == 0 {
			continue
		}
		ok, err := s.mgr.ReplaceNodeTrust(id, next)
		if err != nil {
			return 0, err
		}
		wrote = wrote || ok
		for _, c := range changed {
			changedPeers[c] = true
		}
	}
	if wrote {
		if err := s.reloadAll(ctx); err != nil {
			return len(changedPeers), err
		}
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
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := s.RefreshPeerAddresses(ctx); err != nil && ctx.Err() == nil && log != nil {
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
