// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"fmt"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// The health that the cluster overview and the cluster summary report (issue 126). The store judges the servers, the groups and
// the buckets; here it is made consistent with what else the answer shows: an open critical alert, alerts that could not be
// counted, and a leader that could not be asked. The cluster is not called healthy when the answer does not know it.

// judgeHealth lowers "healthy" to "degraded" for every reason it adds; "critical" and "degraded" stay as the store said.
func judgeHealth(sum store.ClusterSummary, alerts api.OpenAlerts, leaderSilent bool) (health string, reasons []string) {
	health, reasons = sum.Health, append([]string{}, sum.HealthReasons...)
	lower := func(why string) {
		reasons = append(reasons, why)
		if health == "healthy" {
			health = "degraded"
		}
	}
	if alerts.Critical > 0 {
		lower(fmt.Sprintf("%d critical alerts are open", alerts.Critical))
	}
	if alerts.Partial {
		lower("not every server could be asked for its alerts, so the health of the cluster is not fully known")
	}
	if leaderSilent {
		lower("the manager leader did not answer: the automatic failover settings shown are this server's copy and may be out of date")
	}
	return health, reasons
}

// leaderGone tells that this server has not heard the leader lately: a read is then not sent to it (it would only wait for its time limit).
func (s *Server) leaderGone() bool { return s.deps.LeaderTrusted != nil && !s.deps.LeaderTrusted() }

// leaderSettings are the cluster settings as the manager leader has them. A follower's own copy of the system database may not carry them (cluster status showed
// automatic failover off after it was switched on, issue 126). silent is true when this is a follower and the leader did not answer.
func (s *Server) leaderSettings(c *call, r *http.Request, local api.ClusterSettings) (settings api.ClusterSettings, silent bool) {
	fw, ok := s.canAskLeader(c, r)
	if !ok {
		return local, false
	}
	if _, self, err := fw.Leader(r.Context()); err == nil && self {
		return local, false
	}
	var out api.ClusterSettings
	if s.leaderGone() || !s.askLeaderRead(c, r, fw, "getClusterSettings", nil, &out) {
		return local, true
	}
	return out, false
}

// underReplicated counts the groups below the replica target that the leader's settings name.
func underReplicated(sum store.ClusterSummary, replicaCount int) int {
	target := max(0, min(replicaCount, sum.Servers.Total-1, 3))
	n := 0
	for _, standbys := range sum.StandbyCounts {
		if standbys < target {
			n++
		}
	}
	return n
}
