// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// withOwnPeer returns the server ids of the recorded trust with self added once, in order. It
// is the list EnsureOwnTrust applies; the second result tells whether self was missing.
func withOwnPeer(recorded []string, self string) ([]string, bool) {
	out := make([]string, 0, len(recorded)+1)
	have := false
	for _, id := range recorded {
		if id == self {
			have = true
		}
		out = append(out, id)
	}
	if !have {
		out = append(out, self)
		sort.Strings(out)
	}
	return out, !have
}

// EnsureOwnTrust makes the instance of this server accept its own certificate at its own network
// address, with the certificate settings of the cluster, so that the server reaches its own node
// the way every node of a cluster of several servers reaches the others (design D3; issue 68).
// The node catalogue (kingres.node) names this server by its host name, which resolves to the
// network address of the machine or container; the sharding extension (restore points, the
// deadlock detector, the recovery of prepared transactions) connects there. The rules that
// ApplyTrust writes are made on the first server added, so a cluster of one server never had
// them. The rules of the server itself are limited to the service role (kingresd): the extension reaches its own node as that role (restore points, the background workers) and every other
// role, a client of the host that connects to the own address or to loopback with TLS and a password, finds no certificate rule and meets the password rules as before (review of 0.4.1, H1).
// It does nothing when the recorded trust already names this server, and it keeps every
// peer the instance already trusts. rules and tlsRequired are the stored network rules.
func (s *Service) EnsureOwnTrust(ctx context.Context, rules []api.NetworkAccessRule, tlsRequired bool) (bool, error) {
	if !s.Enabled() || !s.mgr.Exists(NodeID) || s.cfg.ServerHost == "" {
		return false, nil
	}
	s.trustMu.Lock()
	defer s.trustMu.Unlock()
	ids, missing := withOwnPeer(trustedHosts(s.mgr, s.ruleIDs()), s.cfg.ServerHost)
	if !missing {
		return false, nil
	}
	req := wire.TrustRequest{Rules: rules, TLSRequired: tlsRequired}
	for _, id := range ids {
		req.Peers = append(req.Peers, wire.PeerInfo{ServerID: id})
	}
	if err := s.applyTrustLimited(ctx, req, s.cfg.ServerHost, []string{instance.ServiceRole}); err != nil {
		return false, err
	}
	return true, nil
}
