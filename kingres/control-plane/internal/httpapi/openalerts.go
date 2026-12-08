// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/gather"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The open-alert counts of the cluster overview (contract 0.53.0, issue 66). Every server counts the open alerts of its own
// store (the table kingres_cp.alert and, while its system database is a standby, the local file store of ADR 0065) with
// monitor.CountOpen, which reads the set that listAlerts shows for state=open. The server that answers asks every other server
// for that count with the gathered form of getClusterSummary (a few numbers, not pages of alerts), under the same bound as the
// other cluster-wide reads, and adds them up. A server that does not answer, or runs a version that does not know the gathered
// call (0.3.x refuses it), is named in missingServers and the counts are partial: its count is missing, never zero.

// gatheredOpenAlerts is what a server answers to the gathered getClusterSummary: its own counts. The pointer tells an answer of a
// version that does not count (no member) from zero.
type gatheredOpenAlerts struct {
	OpenAlerts *api.OpenAlerts `json:"openAlerts"`
}

// localOpenAlerts counts the open alerts of this server. A server without a managed instance (or without a way to reach its system database) has no alert store and counts zero.
func (s *Server) localOpenAlerts(ctx context.Context) (api.OpenAlerts, error) {
	if s.deps.OpenAlertCounter != nil {
		return s.deps.OpenAlertCounter(ctx)
	}
	if s.deps.Ops == nil || s.deps.Ops.Service == nil {
		return api.OpenAlerts{}, nil
	}
	conn, err := s.deps.Ops.Service.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return api.OpenAlerts{}, errors.Join(errUnavailable, err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }() //nolint:contextcheck // closing must outlive the request context
	return monitor.CountOpen(ctx, conn, s.selfOrdinal(ctx))
}

// clusterOpenAlerts counts the open alerts of the whole cluster. It never fails: what cannot be counted is named as missing.
func (s *Server) clusterOpenAlerts(c *call, r *http.Request) api.OpenAlerts {
	ctx := r.Context()
	self := s.localServerID(ctx)
	var total api.OpenAlerts
	var missing []gather.Missing
	unnamed := false

	lctx, cancel := context.WithTimeout(ctx, s.gatherTimeout())
	local, err := s.localOpenAlerts(lctx)
	cancel()
	if err != nil {
		s.log.Warn("the open alerts of this server cannot be counted", "request_id", stateOf(r).id, "error", err)
		if self != nil {
			missing = append(missing, gather.Missing{ServerID: *self, Reason: gather.ReasonUnreachable})
		} else {
			unnamed = true
		}
	} else {
		addAlertCounts(&total, local)
	}

	if s.deps.Gatherer != nil {
		peers, err := s.otherServers(ctx, self, "")
		if err != nil {
			s.log.Warn("the list of servers cannot be read; counting the alerts of this server only", "request_id", stateOf(r).id, "error", err)
		}
		out := s.askAll(c, r, "getClusterSummary", peers, maxGatherAnswer)
		for _, oc := range out {
			if oc.Err != nil {
				continue
			}
			var ga gatheredOpenAlerts
			if json.Unmarshal(oc.Body, &ga) != nil || ga.OpenAlerts == nil || ga.OpenAlerts.Critical < 0 || ga.OpenAlerts.Warning < 0 || ga.OpenAlerts.Info < 0 {
				missing = append(missing, gather.Missing{ServerID: oc.Peer.ID, Reason: gather.ReasonInvalid})
				continue
			}
			addAlertCounts(&total, *ga.OpenAlerts)
		}
		missing = append(missing, gather.MissingOf(out)...)
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].ServerID < missing[j].ServerID })
	total.Partial = unnamed || len(missing) > 0
	total.MissingServers = missingToAPI(missing)
	return total
}

func addAlertCounts(t *api.OpenAlerts, o api.OpenAlerts) {
	t.Critical += o.Critical
	t.Warning += o.Warning
	t.Info += o.Info
}
