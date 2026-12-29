// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"math"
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
	// Alerts names the counted ones, so that an alert that two servers hold (gather.AlertIdentity) is counted once. It is
	// left out when there are very many.
	Alerts []countedAlert `json:"alerts,omitempty"`
}

type countedAlert struct {
	Identity string `json:"identity"`
	Severity string `json:"severity"`
}

// maxNamedAlerts bounds the alerts that a gathered count names.
const maxNamedAlerts = 5000

func namedAlerts(open []api.Alert) []countedAlert {
	if len(open) > maxNamedAlerts {
		return nil
	}
	out := make([]countedAlert, len(open))
	for i, a := range open {
		out[i] = countedAlert{Identity: gather.AlertIdentity(a), Severity: a.Severity}
	}
	return out
}

// dropCounted takes from t the alerts of one server that seen has already, and adds the others to seen.
func dropCounted(t *api.OpenAlerts, seen map[string]bool, alerts []countedAlert) {
	for _, a := range alerts {
		if !seen[a.Identity] {
			seen[a.Identity] = true
			continue
		}
		var n *int
		switch a.Severity {
		case "critical":
			n = &t.Critical
		case "warning":
			n = &t.Warning
		case "info":
			n = &t.Info
		}
		if n != nil && *n > 0 {
			*n--
		}
	}
}

// localOpenAlerts counts the open alerts of this server and names them. A server without a managed instance (or without a way to reach its system database) has no alert store and counts zero.
func (s *Server) localOpenAlerts(ctx context.Context) (api.OpenAlerts, []countedAlert, error) {
	if s.deps.OpenAlertCounter != nil {
		counts, err := s.deps.OpenAlertCounter(ctx)
		return counts, nil, err
	}
	var open []api.Alert
	switch {
	case s.deps.OpenAlertLister != nil:
		var err error
		if open, err = s.deps.OpenAlertLister(ctx); err != nil {
			return api.OpenAlerts{}, nil, err
		}
	case s.deps.Ops == nil || s.deps.Ops.Service == nil:
		return api.OpenAlerts{}, nil, nil
	default:
		conn, err := s.deps.Ops.Service.ServiceConn(ctx, sysdb.Database)
		if err != nil {
			return api.OpenAlerts{}, nil, errors.Join(errUnavailable, err)
		}
		defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }() //nolint:contextcheck // closing must outlive the request context
		if open, err = monitor.ListOpen(ctx, conn, s.selfOrdinal(ctx)); err != nil {
			return api.OpenAlerts{}, nil, err
		}
	}
	return monitor.TallyBounded(open), namedAlerts(open), nil
}

// clusterOpenAlerts counts the open alerts of the whole cluster. It never fails: what cannot be counted is named as missing.
func (s *Server) clusterOpenAlerts(c *call, r *http.Request) api.OpenAlerts {
	ctx := r.Context()
	self := s.localServerID(ctx)
	var total api.OpenAlerts
	var missing []gather.Missing
	unnamed := false

	// The local count runs while the peers are asked, so the worst case is one bound, not two.
	type localResult struct {
		counts api.OpenAlerts
		named  []countedAlert
		err    error
	}
	localDone := make(chan localResult, 1)
	go func() {
		lctx, cancel := context.WithTimeout(ctx, s.gatherTimeout())
		defer cancel()
		counts, named, err := s.localOpenAlerts(lctx)
		localDone <- localResult{counts, named, err}
	}()
	var out []gather.Outcome
	seen := map[string]bool{}
	takeLocal := func() {
		lr := <-localDone
		defer func() { dropCounted(&total, seen, lr.named) }()
		switch {
		case lr.err != nil:
			s.log.Warn("the open alerts of this server cannot be counted", "request_id", stateOf(r).id, "error", lr.err)
			if self != nil {
				missing = append(missing, gather.Missing{ServerID: *self, Reason: gather.ReasonUnreachable})
			} else {
				unnamed = true
			}
		case lr.counts.Partial || !addAlertCounts(&total, lr.counts):
			// The count of this server hit its bound (monitor.CountOpen) or cannot be added without overflow: it is not a complete number, so
			// it is not presented as one. Reason invalidAnswer is the existing value for an answer that cannot be taken as it is.
			s.log.Warn("the open alerts of this server are not a complete count", "request_id", stateOf(r).id)
			if self != nil {
				missing = append(missing, gather.Missing{ServerID: *self, Reason: gather.ReasonInvalid})
			} else {
				unnamed = true
			}
			addAlertCounts(&total, lr.counts)
		}
	}
	if s.deps.Gatherer != nil {
		peers, err := s.otherServers(ctx, self, "")
		if err != nil {
			s.log.Warn("the list of servers cannot be read; counting the alerts of this server only", "request_id", stateOf(r).id, "error", err)
		}
		out = s.askAll(c, r, "getClusterSummary", peers, maxGatherAnswer)
		// This server's own count is added first, so that an overflow is blamed on a peer.
		takeLocal()
		for _, oc := range out {
			if oc.Err != nil {
				continue
			}
			var ga gatheredOpenAlerts
			if json.Unmarshal(oc.Body, &ga) != nil || ga.OpenAlerts == nil || ga.OpenAlerts.Critical < 0 || ga.OpenAlerts.Warning < 0 || ga.OpenAlerts.Info < 0 || !addAlertCounts(&total, *ga.OpenAlerts) {
				missing = append(missing, gather.Missing{ServerID: oc.Peer.ID, Reason: gather.ReasonInvalid})
				continue
			}
			dropCounted(&total, seen, ga.Alerts)
		}
		missing = append(missing, gather.MissingOf(out)...)
	}
	if s.deps.Gatherer == nil {
		takeLocal()
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].ServerID < missing[j].ServerID })
	total.Partial = unnamed || len(missing) > 0
	total.MissingServers = missingToAPI(missing)
	return total
}

// addAlertCounts adds o to t. When a sum would overflow it changes nothing and returns false.
func addAlertCounts(t *api.OpenAlerts, o api.OpenAlerts) bool {
	if o.Critical > math.MaxInt-t.Critical || o.Warning > math.MaxInt-t.Warning || o.Info > math.MaxInt-t.Info {
		return false
	}
	t.Critical += o.Critical
	t.Warning += o.Warning
	t.Info += o.Info
	return true
}
